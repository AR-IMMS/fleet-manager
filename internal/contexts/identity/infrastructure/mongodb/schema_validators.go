package mongodb

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	uuidPattern   = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
	uidHexPattern = "^[0-9a-f]{32}$"
)

type collectionValidatorSpec struct {
	name      string
	validator bson.M
}

func supportCollectionNames() []string {
	return []string{
		invitationsCollectionName,
		invitationEscrowName,
		attemptsCollectionName,
		uninstallOutboxCollectionName,
	}
}

func coreCollectionSpecs() []collectionValidatorSpec {
	return []collectionValidatorSpec{
		{
			name: agentsCollectionName,
			validator: bson.M{
				"$jsonSchema": bson.M{
					"bsonType":             "object",
					"required":             bson.A{"_id", "registered_at"},
					"additionalProperties": false,
					"properties": bson.M{
						"_id":                    bson.M{"bsonType": "string", "pattern": uuidPattern},
						"registered_at":          bson.M{"bsonType": "date"},
						"last_seen_at":           bson.M{"bsonType": "date"},
						"enrollment_id":          bson.M{"bsonType": "string", "minLength": int32(1)},
						"observation_generation": bson.M{"bsonType": bson.A{"int", "long"}, "minimum": int32(0)},
						"observation":            bson.M{"bsonType": "object"},
						"discovery":              bson.M{"bsonType": "object"},
						"lifecycle_status":       bson.M{"bsonType": "string", "enum": bson.A{"ACTIVE", "STALE"}},
						"stale_since":            bson.M{"bsonType": "date"},
					},
				},
			},
		},
		{
			name: enrollmentsCollectionName,
			validator: bson.M{
				"$jsonSchema": bson.M{
					"bsonType":             "object",
					"required":             bson.A{"_id", "agent_id", "invitation_id", "status", "enrolled_at"},
					"additionalProperties": false,
					"properties": bson.M{
						"_id":                bson.M{"bsonType": "string", "minLength": int32(1)},
						"agent_id":           bson.M{"bsonType": "string", "pattern": uuidPattern},
						"invitation_id":      bson.M{"bsonType": "string", "minLength": int32(1)},
						"node_id":            bson.M{"bsonType": "string", "minLength": int32(1)},
						"status":             bson.M{"bsonType": "string", "enum": bson.A{"ACTIVE", "REVOKED"}},
						"enrolled_at":        bson.M{"bsonType": "date"},
						"revoked_at":         bson.M{"bsonType": "date"},
						"event_published_at": bson.M{"bsonType": "date"},
					},
				},
			},
		},
		{
			name: credentialsCollectionName,
			validator: bson.M{
				"$jsonSchema": bson.M{
					"bsonType":             "object",
					"required":             bson.A{"_id", "enrollment_id", "agent_id", "credential_hash", "scope", "status", "issued_at"},
					"additionalProperties": false,
					"properties": bson.M{
						"_id":             bson.M{"bsonType": "string", "minLength": int32(1)},
						"enrollment_id":   bson.M{"bsonType": "string", "minLength": int32(1)},
						"agent_id":        bson.M{"bsonType": "string", "pattern": uuidPattern},
						"credential_hash": bson.M{"bsonType": "string", "minLength": int32(1)},
						"scope":           bson.M{"bsonType": "string", "enum": bson.A{"opamp.connect", "otlp.write"}},
						"status":          bson.M{"bsonType": "string", "enum": bson.A{"ACTIVE", "REVOKED"}},
						"issued_at":       bson.M{"bsonType": "date"},
						"expires_at":      bson.M{"bsonType": "date"},
						"revoked_at":      bson.M{"bsonType": "date"},
						"instance_uid":    bson.M{"bsonType": "string", "pattern": uidHexPattern},
					},
					"not": bson.M{
						"required": bson.A{"instance_uid"},
						"properties": bson.M{
							"scope": bson.M{"enum": bson.A{"otlp.write"}},
						},
					},
				},
			},
		},
	}
}

func enrollmentIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "invitation_id", Value: 1}},
			Options: options.Index().SetName("invitation_id_1").SetUnique(true),
		},
		{
			Keys: bson.D{{Key: "agent_id", Value: 1}},
			Options: options.Index().SetName("agent_id_active_1").SetUnique(true).
				SetPartialFilterExpression(bson.M{"status": "ACTIVE"}),
		},
		{
			Keys: bson.D{{Key: "node_id", Value: 1}},
			Options: options.Index().SetName("node_id_active_1").SetUnique(true).
				SetPartialFilterExpression(bson.M{"node_id": bson.M{"$type": "string"}, "status": "ACTIVE"}),
		},
		{
			Keys:    bson.D{{Key: "agent_id", Value: 1}, {Key: "enrolled_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("agent_id_enrolled_at_1"),
		},
		{
			Keys:    bson.D{{Key: "agent_id", Value: 1}, {Key: "status", Value: 1}, {Key: "enrolled_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("agent_id_status_enrolled_at_1"),
		},
		{
			Keys:    bson.D{{Key: "node_id", Value: 1}, {Key: "status", Value: 1}, {Key: "enrolled_at", Value: -1}, {Key: "_id", Value: -1}},
			Options: options.Index().SetName("node_id_status_enrolled_at_1"),
		},
		{
			Keys:    bson.D{{Key: "enrolled_at", Value: 1}},
			Options: options.Index().SetName("enrolled_at_1"),
		},
		{
			Keys:    bson.D{{Key: "event_published_at", Value: 1}, {Key: "enrolled_at", Value: 1}},
			Options: options.Index().SetName("event_published_at_1_enrolled_at_1"),
		},
	}
}

func credentialIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "credential_hash", Value: 1}},
			Options: options.Index().SetName("credential_hash_1").SetUnique(true),
		},
		{
			Keys: bson.D{{Key: "enrollment_id", Value: 1}, {Key: "scope", Value: 1}},
			Options: options.Index().SetName("enrollment_id_1_scope_active_1").SetUnique(true).
				SetPartialFilterExpression(bson.M{"status": "ACTIVE"}),
		},
		{
			Keys: bson.D{{Key: "instance_uid", Value: 1}},
			Options: options.Index().SetName("instance_uid_active_opamp_1").SetUnique(true).
				SetPartialFilterExpression(bson.M{"instance_uid": bson.M{"$type": "string"}, "scope": "opamp.connect", "status": "ACTIVE"}),
		},
		{
			Keys:    bson.D{{Key: "enrollment_id", Value: 1}},
			Options: options.Index().SetName("enrollment_id_1"),
		},
	}
}
