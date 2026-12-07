package mongodb

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// CloseGate acquires exclusive lifecycle ownership and records the binding snapshot
// in the same transaction. A replay returns the original snapshot, even after
// completion; it never reacquires ownership or reads a newer binding.
func (s *MongoEnrollmentStore) CloseGate(ctx context.Context, nodeID, operationID string) (port.EnrollmentGateTransition, error) {
	if err := durabilityFault(ctx, s.database.Name(), operationID, "close", "before-transaction"); err != nil {
		return port.EnrollmentGateTransition{}, err
	}
	value, err := s.runGateTransaction(ctx, func(txCtx context.Context) (any, error) {
		operations := s.database.Collection(gateOperationsName)
		var prior gateOperationRecord
		err := operations.FindOne(txCtx, bson.M{"_id": operationID}).Decode(&prior)
		if err == nil {
			if prior.NodeID != nodeID || prior.Kind != gateOperationTransition || prior.Transition == nil {
				return nil, domain.ErrEnrollmentConflict
			}
			return prior.Transition.toPort(nodeID, operationID), nil
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return nil, err
		}
		gates := s.database.Collection(gatesCollectionName)
		gate, err := s.loadOrCreateGate(txCtx, nodeID)
		if err != nil {
			return nil, err
		}
		if gate.PendingOperationID != "" {
			return nil, domain.ErrEnrollmentConflict
		}
		previous := gate.Status
		gate.Version++
		snapshot, err := s.snapshotGate(txCtx, gate, previous)
		if err != nil {
			return nil, err
		}
		// Writing the same gate document as touchOpenGate serializes this
		// snapshot against invitation creation and credential exchange.
		if _, err := gates.UpdateOne(txCtx, bson.M{"_id": nodeID}, bson.M{"$set": bson.M{
			"status": string(domain.EnrollmentGateClosed), "version": gate.Version,
			"pending_operation_id": operationID, "previous_state": previous,
		}}); err != nil {
			return nil, err
		}
		if _, err := operations.InsertOne(txCtx, gateOperationRecord{
			OperationID: operationID, NodeID: nodeID, Kind: gateOperationTransition, Transition: &snapshot,
		}); err != nil {
			return nil, err
		}
		if err := durabilityFault(txCtx, s.database.Name(), operationID, "close", "before-commit"); err != nil {
			return nil, err
		}
		return snapshot.toPort(nodeID, operationID), nil
	})
	if err != nil {
		return port.EnrollmentGateTransition{}, err
	}
	transition, ok := value.(port.EnrollmentGateTransition)
	if !ok {
		return port.EnrollmentGateTransition{}, errEnrollmentStoreUnavailable
	}
	if err := durabilityFault(ctx, s.database.Name(), operationID, "close", "after-commit"); err != nil {
		return port.EnrollmentGateTransition{}, err
	}
	return transition, nil
}

// snapshotGate reads the active Enrollment and OpAMP credential from the
// transaction snapshot. The OpAMP credential ID is the technical binding fence.
func (s *MongoEnrollmentStore) snapshotGate(ctx context.Context, gate gateRecord, previous string) (gateTransitionSnapshot, error) {
	snapshot := gateTransitionSnapshot{Version: gate.Version, PreviousState: previous}
	var activeEnrollment enrollmentRecord
	err := s.database.Collection(enrollmentsCollectionName).FindOne(
		ctx,
		bson.M{"node_id": gate.NodeID, "status": string(domain.EnrollmentActive)},
	).Decode(&activeEnrollment)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return snapshot, nil
	}
	if err != nil {
		return gateTransitionSnapshot{}, err
	}
	var opampCred credentialRecord
	err = s.database.Collection(credentialsCollectionName).FindOne(ctx, bson.M{
		"enrollment_id": activeEnrollment.ID,
		"agent_id":      activeEnrollment.AgentID,
		"scope":         string(domain.ScopeOpAMPConnect),
		"status":        string(domain.CredentialActive),
	}).Decode(&opampCred)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return gateTransitionSnapshot{}, domain.ErrEnrollmentConflict
	}
	if err != nil {
		return gateTransitionSnapshot{}, err
	}
	snapshot.ActiveInstallationID = activeEnrollment.AgentID
	snapshot.ActiveBindingID = opampCred.ID
	return snapshot, nil
}

// CompleteGate releases ownership only for the acquired version. Both the gate
// update and completion outcome commit atomically. Identical historical retries
// succeed without touching the current gate; changed requests conflict.
func (s *MongoEnrollmentStore) CompleteGate(ctx context.Context, nodeID, operationID string, version int64, state domain.EnrollmentGateStatus) error {
	if version <= 0 || (state != domain.EnrollmentGateOpen && state != domain.EnrollmentGateClosed) {
		return domain.ErrEnrollmentConflict
	}
	if err := durabilityFault(ctx, s.database.Name(), operationID, "complete", "before-transaction"); err != nil {
		return err
	}
	_, err := s.runGateTransaction(ctx, func(txCtx context.Context) (any, error) {
		operations := s.database.Collection(gateOperationsName)
		var prior gateOperationRecord
		err := operations.FindOne(txCtx, bson.M{"_id": operationID}).Decode(&prior)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, domain.ErrEnrollmentNotFound
		}
		if err != nil {
			return nil, err
		}
		if prior.NodeID != nodeID || prior.Kind != gateOperationTransition || prior.Transition == nil || prior.Transition.Version != version {
			return nil, domain.ErrEnrollmentConflict
		}
		if prior.Completion != nil {
			if prior.Completion.TargetState != string(state) {
				return nil, domain.ErrEnrollmentConflict
			}
			return nil, nil
		}
		result, err := s.database.Collection(gatesCollectionName).UpdateOne(txCtx,
			bson.M{"_id": nodeID, "pending_operation_id": operationID, "version": version, "status": string(domain.EnrollmentGateClosed)},
			bson.M{
				"$set":   bson.M{"status": string(state)},
				"$inc":   bson.M{"version": 1},
				"$unset": bson.M{"pending_operation_id": "", "previous_state": ""},
			})
		if err != nil {
			return nil, err
		}
		if result.MatchedCount != 1 {
			return nil, domain.ErrEnrollmentConflict
		}
		result, err = operations.UpdateOne(txCtx, bson.M{"_id": operationID, "completion": bson.M{"$exists": false}}, bson.M{"$set": bson.M{
			"completion": gateCompletionResult{TargetState: string(state), ResultingVersion: version + 1},
		}})
		if err != nil {
			return nil, err
		}
		if result.MatchedCount != 1 {
			return nil, domain.ErrEnrollmentConflict
		}
		return nil, durabilityFault(txCtx, s.database.Name(), operationID, "complete", "before-commit")
	})
	if err != nil {
		return err
	}
	return durabilityFault(ctx, s.database.Name(), operationID, "complete", "after-commit")
}

// touchOpenGate must run inside the invitation or exchange transaction. Its
// write creates a conflict with concurrent lifecycle transitions, preventing
// a stale OPEN read from authorizing an enrollment after the gate closes.
func (s *MongoEnrollmentStore) touchOpenGate(ctx context.Context, nodeID, agentID string) error {
	gates := s.database.Collection(gatesCollectionName)
	var gate gateRecord
	err := gates.FindOne(ctx, bson.M{"_id": nodeID}).Decode(&gate)
	if errors.Is(err, mongo.ErrNoDocuments) {
		gate = gateRecord{NodeID: nodeID, Status: string(domain.EnrollmentGateOpen), BoundAgentIDs: []string{}}
		if agentID != "" {
			gate.BoundAgentIDs = []string{agentID}
		}
		if _, err := gates.InsertOne(ctx, gate); err != nil {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if gate.Status != string(domain.EnrollmentGateOpen) || gate.PendingOperationID != "" {
		return domain.ErrInvitationRejected
	}
	if agentID != "" {
		for _, boundAgentID := range gate.BoundAgentIDs {
			if boundAgentID != agentID {
				return domain.ErrEnrollmentConflict
			}
		}
	}
	update := bson.M{"$inc": bson.M{"touch": 1}}
	if agentID != "" {
		update["$addToSet"] = bson.M{"bound_agent_ids": agentID}
	}
	result, err := gates.UpdateOne(ctx, bson.M{"_id": nodeID, "status": string(domain.EnrollmentGateOpen)}, update)
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return domain.ErrInvitationRejected
	}
	return nil
}
