package domain

import "time"

// EnrollmentCompleted identifies a committed enrollment generation without secrets.
type EnrollmentCompleted struct {
	EventID       string                  `json:"event_id" bson:"event_id"`
	EventType     string                  `json:"event_type" bson:"event_type"`
	SchemaVersion int                     `json:"schema_version" bson:"schema_version"`
	OccurredAt    time.Time               `json:"occurred_at" bson:"occurred_at"`
	Data          EnrollmentCompletedData `json:"data" bson:"data"`
}

// EnrollmentCompletedData contains only immutable, non-secret identity references.
type EnrollmentCompletedData struct {
	OperationID    string `json:"operation_id" bson:"operation_id"`
	InvitationID   string `json:"invitation_id" bson:"invitation_id"`
	InstallationID string `json:"installation_id" bson:"installation_id"`
	NodeID         string `json:"node_id" bson:"node_id"`
	FleetBindingID string `json:"fleet_binding_id" bson:"fleet_binding_id"`
}
