package session

import (
	"slices"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func TestInventorySnapshotBucketsAndBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cutoff24h := now.Add(-24 * time.Hour)

	r := NewRegistry()

	// 1. Fresh online lease within LivenessBudget and 24h window.
	pOnline, err := domain.NewPrincipal("11111111-1111-4111-8111-111111111111", "enroll-online", "cred-1")
	if err != nil {
		t.Fatal(err)
	}
	lOnline := r.Open(pOnline, func() {})
	if !r.Accept(lOnline, now.Add(-30*time.Second)) {
		t.Fatal("accept online failed")
	}

	// 2. Expired online lease (>= LivenessBudget=90s): treated as Unknown connectivity,
	// but still counted as fresh (< 24h) in FreshLastSeenEnrollmentIDs.
	pExpired, err := domain.NewPrincipal("22222222-2222-4222-8222-222222222222", "enroll-expired", "cred-2")
	if err != nil {
		t.Fatal(err)
	}
	lExpired := r.Open(pExpired, func() {})
	if !r.Accept(lExpired, now.Add(-LivenessBudget)) {
		t.Fatal("accept expired failed")
	}

	// 3. Disconnected offline lease observed recently (within 24h).
	pOfflineFresh, err := domain.NewPrincipal("33333333-3333-4333-8333-333333333333", "enroll-offline-fresh", "cred-3")
	if err != nil {
		t.Fatal(err)
	}
	lOfflineFresh := r.Open(pOfflineFresh, func() {})
	if !r.Accept(lOfflineFresh, now.Add(-23*time.Hour)) {
		t.Fatal("accept offline-fresh failed")
	}
	r.Close(lOfflineFresh, now.Add(-22*time.Hour))

	// 4. Disconnected offline lease whose LastSeenAt is older than 24h.
	pOfflineOld, err := domain.NewPrincipal("44444444-4444-4444-8444-444444444444", "enroll-offline-old", "cred-4")
	if err != nil {
		t.Fatal(err)
	}
	lOfflineOld := r.Open(pOfflineOld, func() {})
	if !r.Accept(lOfflineOld, cutoff24h.Add(-time.Minute)) {
		t.Fatal("accept offline-old failed")
	}
	r.Close(lOfflineOld, cutoff24h)

	snap := r.InventorySnapshot(now, cutoff24h)

	if len(snap.OnlineEnrollmentIDs) != 1 || snap.OnlineEnrollmentIDs[0] != "enroll-online" {
		t.Fatalf("OnlineEnrollmentIDs = %v, want [enroll-online]", snap.OnlineEnrollmentIDs)
	}
	slices.Sort(snap.OfflineEnrollmentIDs)
	wantOffline := []string{"enroll-offline-fresh", "enroll-offline-old"}
	if !slices.Equal(snap.OfflineEnrollmentIDs, wantOffline) {
		t.Fatalf("OfflineEnrollmentIDs = %v, want %v", snap.OfflineEnrollmentIDs, wantOffline)
	}
	slices.Sort(snap.FreshLastSeenEnrollmentIDs)
	wantFresh := []string{"enroll-expired", "enroll-offline-fresh", "enroll-online"}
	if !slices.Equal(snap.FreshLastSeenEnrollmentIDs, wantFresh) {
		t.Fatalf("FreshLastSeenEnrollmentIDs = %v, want %v", snap.FreshLastSeenEnrollmentIDs, wantFresh)
	}
}
