package domain

import (
	"errors"
	"testing"
)

func TestNormalizeConfigurationName(t *testing.T) {
	name, norm, err := NormalizeConfigurationName("  Linux-Prod-Base  ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "Linux-Prod-Base" || norm != "linux-prod-base" {
		t.Fatalf("got (%q, %q), want (Linux-Prod-Base, linux-prod-base)", name, norm)
	}

	if _, _, err := NormalizeConfigurationName("   "); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for blank name, got %v", err)
	}
}

func TestNormalizeAndValidatePlatform(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"linux", "linux", true},
		{" WINDOWS ", "windows", true},
		{"darwin", "", false},
		{"", "", false},
	} {
		got, err := NormalizeAndValidatePlatform(tc.in)
		if tc.ok && (err != nil || got != tc.want) {
			t.Fatalf("NormalizeAndValidatePlatform(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
		if !tc.ok && !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("NormalizeAndValidatePlatform(%q) err = %v, want ErrInvalidRequest", tc.in, err)
		}
	}
}

func TestValidateComponentPlatforms(t *testing.T) {
	catalog := map[ComponentRef]CatalogComponent{
		{Kind: KindReceiver, Type: "journald"}:          {Kind: KindReceiver, Type: "journald", Platforms: []string{"linux"}},
		{Kind: KindReceiver, Type: "windows_event_log"}: {Kind: KindReceiver, Type: "windows_event_log", Platforms: []string{"windows"}},
		{Kind: KindReceiver, Type: "host_metrics"}:      {Kind: KindReceiver, Type: "host_metrics"},
	}
	lookup := func(kind, typ string) (CatalogComponent, bool) {
		c, ok := catalog[ComponentRef{Kind: kind, Type: typ}]
		return c, ok
	}

	if err := ValidateComponentPlatforms("windows", []ComponentRef{{Kind: KindReceiver, Type: "journald"}}, lookup); !errors.Is(err, ErrPlatformComponentIncompatible) {
		t.Fatalf("expected ErrPlatformComponentIncompatible for windows+journald, got %v", err)
	}
	if err := ValidateComponentPlatforms("linux", []ComponentRef{{Kind: KindReceiver, Type: "windows_event_log"}}, lookup); !errors.Is(err, ErrPlatformComponentIncompatible) {
		t.Fatalf("expected ErrPlatformComponentIncompatible for linux+windows_event_log, got %v", err)
	}
	if err := ValidateComponentPlatforms("linux", []ComponentRef{{Kind: KindReceiver, Type: "journald"}, {Kind: KindReceiver, Type: "host_metrics"}}, lookup); err != nil {
		t.Fatalf("expected linux+journald+host_metrics to pass, got %v", err)
	}
	if err := ValidateComponentPlatforms("windows", []ComponentRef{{Kind: KindReceiver, Type: "unknown_custom"}}, lookup); err != nil {
		t.Fatalf("expected unknown component to be allowed, got %v", err)
	}
}

func TestInferPlatformFromComponents(t *testing.T) {
	if got := InferPlatformFromComponents([]ComponentRef{{Kind: KindReceiver, Type: "windows_event_log"}}, "prod-base"); got != "windows" {
		t.Fatalf("got %q, want windows", got)
	}
	if got := InferPlatformFromComponents([]ComponentRef{{Kind: KindReceiver, Type: "host_metrics"}}, "win-host-lhm-v1"); got != "windows" {
		t.Fatalf("got %q, want windows", got)
	}
	if got := InferPlatformFromComponents([]ComponentRef{{Kind: KindReceiver, Type: "journald"}}, "linux-prod-base"); got != "linux" {
		t.Fatalf("got %q, want linux", got)
	}
}
