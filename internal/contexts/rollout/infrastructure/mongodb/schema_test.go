package mongodb

import (
	"slices"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestDeploymentCollectionValidatorAllowsAllDomainStatuses(t *testing.T) {
	validator := deploymentCollectionValidator()
	jsonSchema, ok := validator["$jsonSchema"].(bson.M)
	if !ok {
		t.Fatalf("expected $jsonSchema bson.M, got %T", validator["$jsonSchema"])
	}
	properties, ok := jsonSchema["properties"].(bson.M)
	if !ok {
		t.Fatalf("expected properties bson.M, got %T", jsonSchema["properties"])
	}
	statusSchema, ok := properties["status"].(bson.M)
	if !ok {
		t.Fatalf("expected status bson.M, got %T", properties["status"])
	}
	rawEnum, ok := statusSchema["enum"].(bson.A)
	if !ok {
		t.Fatalf("expected status enum bson.A, got %T", statusSchema["enum"])
	}

	got := make([]string, 0, len(rawEnum))
	for _, entry := range rawEnum {
		value, ok := entry.(string)
		if !ok {
			t.Fatalf("expected string enum entry, got %T", entry)
		}
		got = append(got, value)
	}

	want := []domain.DeploymentStatus{
		domain.DeploymentStatusInProgress,
		domain.DeploymentStatusCompleted,
		domain.DeploymentStatusCompletedWithFailures,
		domain.DeploymentStatusScheduled,
		domain.DeploymentStatusPaused,
		domain.DeploymentStatusRolledBack,
		domain.DeploymentStatusCancelled,
	}
	for _, status := range want {
		if !slices.Contains(got, string(status)) {
			t.Errorf("deploymentCollectionValidator status enum %v missing %q", got, status)
		}
	}
}
