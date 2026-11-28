package mongodb

import (
	"context"
	"errors"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// CloseGate atomically fences exchanges and snapshots the prior state for compensation.
func (s *EnrollmentStore) CloseGate(ctx context.Context, nodeID, operationID string) (application.EnrollmentGateTransition, error) {
	session, err := s.client.StartSession()
	if err != nil {
		return application.EnrollmentGateTransition{}, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	value, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		gates := s.database.Collection(gatesCollectionName)
		var gate gateRecord
		if findErr := gates.FindOne(txCtx, bson.M{"_id": nodeID}).Decode(&gate); errors.Is(findErr, mongo.ErrNoDocuments) {
			gate = gateRecord{NodeID: nodeID, Status: string(domain.EnrollmentGateOpen), BoundAgentIDs: []string{}}
			if _, insertErr := gates.InsertOne(txCtx, gate); insertErr != nil {
				return nil, insertErr
			}
		} else if findErr != nil {
			return nil, findErr
		}
		if gate.PendingOperationID != "" {
			if gate.PendingOperationID != operationID {
				return nil, domain.ErrEnrollmentConflict
			}
			transition, transitionErr := transitionFromGate(txCtx, s.database, gate, gate.PreviousState)
			return transition, transitionErr
		}
		if gate.LastOperationID == operationID {
			transition, transitionErr := transitionFromGate(txCtx, s.database, gate, gate.PreviousState)
			return transition, transitionErr
		}
		previous := gate.Status
		gate.PendingOperationID = operationID
		gate.PreviousState = previous
		gate.Status = string(domain.EnrollmentGateClosed)
		gate.Version++
		if _, updateErr := gates.UpdateOne(txCtx, bson.M{"_id": nodeID}, bson.M{"$set": bson.M{"status": gate.Status, "version": gate.Version, "pending_operation_id": operationID, "previous_state": previous}}); updateErr != nil {
			return nil, updateErr
		}
		transition, transitionErr := transitionFromGate(txCtx, s.database, gate, previous)
		return transition, transitionErr
	})
	if err != nil {
		if errors.Is(err, domain.ErrEnrollmentConflict) {
			return application.EnrollmentGateTransition{}, err
		}
		return application.EnrollmentGateTransition{}, errEnrollmentStoreUnavailable
	}
	transition, ok := value.(application.EnrollmentGateTransition)
	if !ok {
		return application.EnrollmentGateTransition{}, errEnrollmentStoreUnavailable
	}
	return transition, nil
}

func transitionFromGate(ctx context.Context, database *mongo.Database, gate gateRecord, previous string) (application.EnrollmentGateTransition, error) {
	transition := application.EnrollmentGateTransition{NodeID: gate.NodeID, OperationID: gate.PendingOperationID, Version: gate.Version, PreviousState: domain.EnrollmentGateStatus(previous)}
	if transition.OperationID == "" {
		transition.OperationID = gate.LastOperationID
		if gate.LastOperationVersion > 0 {
			transition.Version = gate.LastOperationVersion
		}
	}
	var active record
	if err := database.Collection(collectionName).FindOne(ctx, bson.M{"node_id": gate.NodeID, "status": "ACTIVE"}).Decode(&active); err == nil {
		transition.ActiveInstallationID = active.AgentID
		transition.ActiveBindingID = active.CredentialID
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return application.EnrollmentGateTransition{}, err
	}
	return transition, nil
}

// CompleteGate commits or compensates only the transition version returned by CloseGate.
func (s *EnrollmentStore) CompleteGate(ctx context.Context, nodeID, operationID string, version int64, state domain.EnrollmentGateStatus) error {
	result, err := s.database.Collection(gatesCollectionName).UpdateOne(ctx, bson.M{"_id": nodeID, "pending_operation_id": operationID, "version": version},
		bson.M{"$set": bson.M{"status": string(state), "last_operation_id": operationID, "last_operation_version": version, "last_operation_state": string(state)}, "$inc": bson.M{"version": 1}, "$unset": bson.M{"pending_operation_id": "", "previous_state": ""}})
	if err != nil {
		return errEnrollmentStoreUnavailable
	}
	if result.MatchedCount == 1 {
		return nil
	}
	var gate gateRecord
	if lookupErr := s.database.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": nodeID}).Decode(&gate); lookupErr != nil {
		if errors.Is(lookupErr, mongo.ErrNoDocuments) {
			return domain.ErrEnrollmentNotFound
		}
		return errEnrollmentStoreUnavailable
	}
	if gate.LastOperationID == operationID && gate.LastOperationVersion == version && gate.LastOperationState == string(state) {
		return nil
	}
	return domain.ErrEnrollmentConflict
}

// ChangeGate serializes lifecycle changes against invitation creation and exchange.
func (s *EnrollmentStore) ChangeGate(ctx context.Context, command application.ChangeEnrollmentGateCommand) (domain.EnrollmentGate, error) {
	session, err := s.client.StartSession()
	if err != nil {
		return domain.EnrollmentGate{}, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	transactionResult, err := session.WithTransaction(ctx, func(txCtx context.Context) (any, error) {
		operations := s.database.Collection(gateOperationsName)
		var prior gateOperationRecord
		readErr := operations.FindOne(txCtx, bson.M{"_id": command.OperationID}).Decode(&prior)
		if readErr == nil {
			if prior.NodeID != command.NodeID || prior.Status != string(command.Status) {
				return nil, domain.ErrEnrollmentConflict
			}
			return gateToDomain(prior.Gate), nil
		}
		if !errors.Is(readErr, mongo.ErrNoDocuments) {
			return nil, readErr
		}
		gates := s.database.Collection(gatesCollectionName)
		var gate gateRecord
		if findErr := gates.FindOne(txCtx, bson.M{"_id": command.NodeID}).Decode(&gate); errors.Is(findErr, mongo.ErrNoDocuments) {
			gate = gateRecord{NodeID: command.NodeID, Status: string(domain.EnrollmentGateOpen), BoundAgentIDs: []string{}}
			if _, insertErr := gates.InsertOne(txCtx, gate); insertErr != nil {
				return nil, insertErr
			}
		} else if findErr != nil {
			return nil, findErr
		}
		if gate.PendingOperationID != "" {
			return nil, domain.ErrEnrollmentConflict
		}
		gate.Status = string(command.Status)
		gate.OperationID = command.OperationID
		gate.Version++
		if _, updateErr := gates.UpdateOne(txCtx, bson.M{"_id": command.NodeID}, bson.M{"$set": bson.M{"status": gate.Status, "operation_id": gate.OperationID, "version": gate.Version}}); updateErr != nil {
			return nil, updateErr
		}
		if _, insertErr := operations.InsertOne(txCtx, gateOperationRecord{
			OperationID: command.OperationID, NodeID: command.NodeID, Status: string(command.Status), Gate: gate,
		}); insertErr != nil {
			if mongo.IsDuplicateKeyError(insertErr) {
				return nil, domain.ErrEnrollmentConflict
			}
			return nil, insertErr
		}
		return gateToDomain(gate), nil
	})
	if err != nil {
		if errors.Is(err, domain.ErrEnrollmentConflict) {
			return domain.EnrollmentGate{}, err
		}
		return domain.EnrollmentGate{}, errEnrollmentStoreUnavailable
	}
	gate, ok := transactionResult.(domain.EnrollmentGate)
	if !ok {
		return domain.EnrollmentGate{}, errEnrollmentStoreUnavailable
	}
	return gate, nil
}

func (s *EnrollmentStore) touchOpenGate(ctx context.Context, nodeID, agentID string) error {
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
	if gate.Status != string(domain.EnrollmentGateOpen) {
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

func gateToDomain(record gateRecord) domain.EnrollmentGate {
	return domain.EnrollmentGate{
		NodeID: record.NodeID, Status: domain.EnrollmentGateStatus(record.Status),
		OperationID: record.OperationID, Version: record.Version, BoundAgentIDs: append([]string(nil), record.BoundAgentIDs...),
	}
}
