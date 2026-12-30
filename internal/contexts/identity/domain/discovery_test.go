package domain

import (
	"fmt"
	"testing"
	"time"
)

func TestNormalizeAndValidateDiscoveryMultiSignalAndBounds(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	manySignals := make([]string, 0, 25)
	for i := 0; i < 25; i++ {
		manySignals = append(manySignals, fmt.Sprintf("sig-%02d", i))
	}

	got, err := NormalizeAndValidateDiscovery(AgentDiscovery{
		OS:           "linux",
		DockerAccess: "accessible",
		DetectedStacks: []DetectedStack{
			{
				Stack:        "mysql",
				Supported:    true,
				Source:       "listening_port",
				Confidence:   "high",
				RuntimeEnv:   "SYSTEMD",
				Signals:      manySignals,
				RuleID:       "mysql",
				Priority:     95,
				TemplateHint: "mysql-metrics",
				Ports:        []int{13306},
			},
			{
				Stack:      "clickhouse",
				Supported:  false,
				Source:     "docker_container",
				Confidence: "high",
				RuntimeEnv: "container",
			},
			{
				Stack:      "redis",
				Supported:  true,
				Source:     "config_hint",
				Confidence: "low",
				RuntimeEnv: "host",
			},
		},
	}, now)
	if err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
	if len(got.DetectedStacks) != 3 {
		t.Fatalf("expected 3 stacks, got %d", len(got.DetectedStacks))
	}
	mysql := got.DetectedStacks[0]
	if mysql.RuntimeEnv != "systemd" || len(mysql.Signals) != 16 || mysql.TemplateHint != "mysql-metrics" {
		t.Fatalf("unexpected mysql normalized entry: %+v", mysql)
	}

	// Invalid runtime_env must be rejected.
	if _, err := NormalizeAndValidateDiscovery(AgentDiscovery{
		DockerAccess: "unavailable",
		DetectedStacks: []DetectedStack{
			{Stack: "nginx", Supported: true, Source: "systemd_unit", Confidence: "high", RuntimeEnv: "kubernetes"},
		},
	}, now); err == nil {
		t.Fatal("expected error for invalid runtime_env")
	}
}
