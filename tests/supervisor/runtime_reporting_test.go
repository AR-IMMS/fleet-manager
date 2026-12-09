//go:build supervisor

package supervisor_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// This is a real Supervisor + real OCB Collector test, not the fake G01 child.
func TestNativeRuntimeComponentReporting(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("custom distribution is Linux-only")
	}
	collector := os.Getenv("FLEET_CUSTOM_COLLECTOR_BIN")
	if collector == "" {
		if os.Getenv("FLEET_REQUIRE_CUSTOM_COLLECTOR") == "true" {
			t.Fatal("FLEET_CUSTOM_COLLECTOR_BIN required")
		}
		t.Skip("custom Collector not supplied")
	}
	t.Setenv("FLEET_TEST_COLLECTOR_BIN", collector)
	h := newHarness(t)
	h.reportComponents = true
	srv, _ := h.server(t, nil)
	h.start(t, h.endpoint(srv), filepath.Join(h.root, "native-state"))
	id, err := domain.ParseAgentID(testAgentID)
	if err != nil {
		t.Fatal(err)
	}
	required := []domain.ComponentRef{{Kind: "receiver", Type: "redis"}, {Kind: "receiver", Type: "hostmetrics"}, {Kind: "receiver", Type: "nop"}, {Kind: "exporter", Type: "nop"}, {Kind: "extension", Type: "opamp"}}
	deadline := time.Now().Add(supervisorStartLimit)
	for time.Now().Before(deadline) {
		obs, ok := h.registry.GetObservation(id, testEnrollmentID)
		if ok && obs.Description.ServiceName == "ar-imms-otelcol" && obs.Description.ServiceVersion == "0.1.0" && h.registry.CheckCompatibility(id, testEnrollmentID, required, time.Now().UTC()).Compatible {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	obs, _ := h.registry.GetObservation(id, testEnrollmentID)
	t.Fatalf("native runtime report not compatible: description=%+v components=%+v capabilities=%x", obs.Description, obs.Components, obs.AdvertisedCapabilities)
}
