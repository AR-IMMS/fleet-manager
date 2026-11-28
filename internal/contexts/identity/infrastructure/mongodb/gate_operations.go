package mongodb

import (
	"context"
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// runGateTransaction keeps business state and operation history in one Mongo
// transaction. The driver retries transient transaction errors. A bounded
// additional retry handles duplicate-key races on first gate creation or on
// operation IDs, allowing the next snapshot to resolve the canonical outcome.
func (s *MongoEnrollmentStore) runGateTransaction(ctx context.Context, fn func(context.Context) (any, error)) (any, error) {
	session, err := s.client.StartSession()
	if err != nil {
		return nil, errEnrollmentStoreUnavailable
	}
	defer session.EndSession(ctx)
	for range 3 {
		value, err := session.WithTransaction(ctx, fn)
		if err == nil {
			return value, nil
		}
		if errors.Is(err, domain.ErrEnrollmentConflict) || errors.Is(err, domain.ErrEnrollmentNotFound) {
			return nil, err
		}
		if !mongo.IsDuplicateKeyError(err) || ctx.Err() != nil {
			return nil, errEnrollmentStoreUnavailable
		}
	}
	return nil, errEnrollmentStoreUnavailable
}

// loadOrCreateGate reads or initializes the Node's default OPEN gate. Callers
// must hold a transaction; creating the gate alone does not acquire ownership.
func (s *MongoEnrollmentStore) loadOrCreateGate(ctx context.Context, nodeID string) (gateRecord, error) {
	gates := s.database.Collection(gatesCollectionName)
	var gate gateRecord
	err := gates.FindOne(ctx, bson.M{"_id": nodeID}).Decode(&gate)
	if errors.Is(err, mongo.ErrNoDocuments) {
		gate = gateRecord{NodeID: nodeID, Status: string(domain.EnrollmentGateOpen), BoundAgentIDs: []string{}}
		_, err = gates.InsertOne(ctx, gate)
	}
	if err != nil {
		return gateRecord{}, err
	}
	if gate.Status != string(domain.EnrollmentGateOpen) && gate.Status != string(domain.EnrollmentGateClosed) {
		return gateRecord{}, domain.ErrEnrollmentConflict
	}
	return gate, nil
}

// replayLegacyCompletion recognizes only a provable completed pre-FM04
// transition. Pending legacy transitions require reconciliation because no
// immutable binding snapshot was recorded. This path never mutates the gate.
func (s *MongoEnrollmentStore) replayLegacyCompletion(ctx context.Context, nodeID, operationID string, version int64, state domain.EnrollmentGateStatus) error {
	var gate gateRecord
	err := s.database.Collection(gatesCollectionName).FindOne(ctx, bson.M{"_id": nodeID}).Decode(&gate)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return domain.ErrEnrollmentNotFound
	}
	if err != nil {
		return err
	}
	if gate.LastOperationID == operationID && gate.LastOperationVersion == version && gate.LastOperationState == string(state) {
		return nil
	}
	return domain.ErrEnrollmentConflict
}
