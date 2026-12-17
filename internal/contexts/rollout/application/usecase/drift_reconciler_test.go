package usecase

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/rollout/domain"
)

type batchCountingAgentDir struct {
	agents        map[string]port.LiveAgent
	getAgentCalls int
	batchCalls    int
	lastBatchIDs  []string
}

func (d *batchCountingAgentDir) ListAgents() []port.LiveAgent {
	out := make([]port.LiveAgent, 0, len(d.agents))
	for _, a := range d.agents {
		out = append(out, a)
	}
	return out
}

func (d *batchCountingAgentDir) GetAgent(id string) (port.LiveAgent, bool) {
	d.getAgentCalls++
	a, ok := d.agents[id]
	return a, ok
}

func (d *batchCountingAgentDir) GetAgentsByIDs(_ context.Context, agentIDs []string) map[string]port.LiveAgent {
	d.batchCalls++
	d.lastBatchIDs = append([]string(nil), agentIDs...)
	out := make(map[string]port.LiveAgent, len(agentIDs))
	for _, id := range agentIDs {
		if a, ok := d.agents[id]; ok {
			out[id] = a
		}
	}
	return out
}

func TestDriftReconcilerRunPeriodicSweep_UsesBatchAgentLookup(t *testing.T) {
	agent1 := "99999999-9999-4999-8999-999999999991"
	agent2 := "99999999-9999-4999-8999-999999999992"
	agentOffline := "99999999-9999-4999-8999-999999999993"
	rev1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
	hash1 := strings.Repeat("1", 64)
	otherHash := strings.Repeat("2", 64)

	revs := fakeRevisions{items: map[string]port.RevisionSnapshot{
		rev1: {RevisionID: rev1, SHA256: hash1, RawYAML: "service:\n"},
	}}
	assignStore := &fakeStore{byAgent: map[string]domain.Assignment{
		agent1: {
			AgentID:           agent1,
			EnrollmentID:      "enroll-1",
			ManagedBy:         domain.ManagedByPolicy,
			OwnerID:           "pol-1",
			DesiredRevisionID: rev1,
			DesiredHash:       hash1,
			State:             domain.AssignmentStatePending,
		},
		agent2: {
			AgentID:           agent2,
			EnrollmentID:      "enroll-2",
			ManagedBy:         domain.ManagedByPolicy,
			OwnerID:           "pol-1",
			DesiredRevisionID: rev1,
			DesiredHash:       hash1,
			EffectiveHash:     hash1,
			ReportedHash:      hash1,
			ReportedStatus:    "APPLIED",
			ReportedHealthy:   true,
			State:             domain.AssignmentStateConverged,
		},
		agentOffline: {
			AgentID:           agentOffline,
			EnrollmentID:      "enroll-3",
			ManagedBy:         domain.ManagedByPolicy,
			OwnerID:           "pol-1",
			DesiredRevisionID: rev1,
			DesiredHash:       hash1,
			State:             domain.AssignmentStatePending,
		},
	}}
	delivery := &fakeDelivery{
		compat: port.CompatibilityCheck{
			EnrollmentID: "enroll-1",
			Live:         true,
			OS:           "linux",
			Compatible:   true,
		},
	}
	reconcilerUC := AgentReconcilerUseCase{Store: assignStore, Revisions: revs, Delivery: delivery}
	dispatcher := &stubPolicyDispatcher{store: assignStore, uc: reconcilerUC}
	dir := &batchCountingAgentDir{agents: map[string]port.LiveAgent{
		agent1: {
			AgentID:            agent1,
			EnrollmentID:       "enroll-1",
			Online:             true,
			OS:                 "linux",
			ComponentsComplete: true,
		},
		agent2: {
			AgentID:                agent2,
			EnrollmentID:           "enroll-2",
			Online:                 true,
			OS:                     "linux",
			ComponentsComplete:     true,
			EffectiveConfigHashHex: otherHash, // drifted
		},
		agentOffline: {
			AgentID:            agentOffline,
			EnrollmentID:       "enroll-3",
			Online:             false,
			OS:                 "linux",
			ComponentsComplete: true,
		},
	}}

	uc := DriftReconcilerUseCase{
		Store:      assignStore,
		Agents:     dir,
		Reconciler: dispatcher,
		Now:        func() time.Time { return time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC) },
	}
	reconciled, err := uc.RunPeriodicSweep(context.Background())
	if err != nil {
		t.Fatalf("RunPeriodicSweep() error = %v", err)
	}
	if reconciled != 2 {
		t.Fatalf("reconciled = %d, want 2", reconciled)
	}
	if dir.batchCalls != 1 {
		t.Fatalf("GetAgentsByIDs calls = %d, want 1", dir.batchCalls)
	}
	if dir.getAgentCalls != 0 {
		t.Fatalf("per-agent GetAgent calls = %d, want 0", dir.getAgentCalls)
	}
	if len(dir.lastBatchIDs) != 3 {
		t.Fatalf("batch candidate count = %d, want 3", len(dir.lastBatchIDs))
	}
}
