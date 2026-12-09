package opamp

import (
	"testing"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	"github.com/open-telemetry/opamp-go/protobufs"
)

func TestRuntimeComponentReportingWire(t *testing.T) {
	p, err := validVerifier(t.Context(), "valid")
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, serverConfig(t), validVerifier)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	conn := wireDial(t, t, srv, "valid")
	uid := []byte("0123456789abcdef")
	caps := uint64(protobufs.AgentCapabilities_AgentCapabilities_ReportsAvailableComponents) | uint64(protobufs.AgentCapabilities_AgentCapabilities_AcceptsRemoteConfig)
	msg := &protobufs.AgentToServer{InstanceUid: uid, SequenceNum: 1, Capabilities: caps, AgentDescription: &protobufs.AgentDescription{IdentifyingAttributes: []*protobufs.KeyValue{stringAttribute("service.name", "ar-imms-otelcol"), stringAttribute("service.version", "0.1.0")}, NonIdentifyingAttributes: []*protobufs.KeyValue{stringAttribute("os.type", "linux")}}, AvailableComponents: &protobufs.AvailableComponents{Hash: []byte{1}}}
	reply := wireExchange(t, conn, msg)
	fullFlag := uint64(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState)
	componentsFlag := uint64(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportAvailableComponents)
	if reply.GetFlags()&(fullFlag|componentsFlag) != fullFlag|componentsFlag {
		t.Fatalf("expected both flags: %x", reply.GetFlags())
	}
	msg = &protobufs.AgentToServer{InstanceUid: uid, SequenceNum: 2, Capabilities: caps, AvailableComponents: &protobufs.AvailableComponents{Hash: []byte{1}, Components: map[string]*protobufs.ComponentDetails{
		"receivers": {SubComponentMap: map[string]*protobufs.ComponentDetails{"redis": {}}}, "processors": {}, "exporters": {}, "extensions": {}, "connectors": {},
	}}}
	reply = wireExchange(t, conn, msg)
	if reply.GetFlags()&componentsFlag != 0 {
		t.Fatal("full report requested again")
	}
	result := srv.callbacks.Sessions().CheckCompatibility(p.AgentID(), p.EnrollmentID(), []domain.ComponentRef{{Kind: "receiver", Type: "redis"}}, time.Now().UTC())
	if !result.Compatible {
		t.Fatalf("full report not accepted: %+v", result)
	}
}

func TestMalformedComponentReportCannotRetainMatchingHash(t *testing.T) {
	got := normalizeComponents(&protobufs.AvailableComponents{Hash: []byte{1}, Components: map[string]*protobufs.ComponentDetails{"receivers": nil}})
	if got.Complete || got.Hash != "" {
		t.Fatalf("malformed report retained hash: %+v", got)
	}
}
