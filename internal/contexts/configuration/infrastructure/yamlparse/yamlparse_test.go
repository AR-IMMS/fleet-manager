package yamlparse

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/configuration/domain"
	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

func TestExtractorHandlesPipelinesExtensionsAndConnectors(t *testing.T) {
	rawYAML := `
extensions:
  health_check: {}
  bearertokenauth/client:
    token: ${env:OTLP_TOKEN}
receivers:
  otlp:
    protocols:
      grpc: {}
connectors:
  spanmetrics/prod: {}
processors:
  batch: {}
exporters:
  otlphttp/prod:
    endpoint: https://example.invalid:4318
service:
  extensions: [health_check, bearertokenauth/client]
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [spanmetrics/prod, otlphttp/prod]
    metrics:
      receivers: [spanmetrics/prod]
      exporters: [otlphttp/prod]
`
	got, err := NewExtractor().Extract(rawYAML)
	if err != nil {
		t.Fatalf("Extract() unexpected error: %v", err)
	}
	want := []domain.ComponentRef{
		{Kind: "connector", Type: "spanmetrics"},
		{Kind: "exporter", Type: "otlphttp"},
		{Kind: "extension", Type: "bearertokenauth"},
		{Kind: "extension", Type: "health_check"},
		{Kind: "processor", Type: "batch"},
		{Kind: "receiver", Type: "otlp"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Extract() = %+v, want %+v", got, want)
	}
}

func TestExtractorRejectsInvalidOrMultiDocumentYAML(t *testing.T) {
	if _, err := NewExtractor().Extract("receivers:\n\tbad"); !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for bad YAML, got %v", err)
	}
	if _, err := NewExtractor().Extract("receivers:\n  otlp:\n---\nreceivers:\n  nop:\n"); !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for multi-doc YAML, got %v", err)
	}
}

func TestSecretGuardAllowsEnvReferencesAndNonSecretDefaults(t *testing.T) {
	rawYAML := `
extensions:
  bearertokenauth:
    token: ${env:OTLP_BEARER_TOKEN}
exporters:
  otlphttp:
    endpoint: ${env:OTLP_ENDPOINT:-https://collector.example.invalid:4318}
    headers:
      Authorization: Bearer ${env:OTLP_HEADER_TOKEN}
      x-api-key: ${env:OTLP_API_KEY}
  postgresql:
    dsn: postgres://otel:${env:PG_PASS}@db.example.invalid:5432/metrics
`
	vars, err := NewSecretGuard().Check(rawYAML)
	if err != nil {
		t.Fatalf("Check() unexpected error: %v", err)
	}
	want := []string{"OTLP_API_KEY", "OTLP_BEARER_TOKEN", "OTLP_ENDPOINT", "OTLP_HEADER_TOKEN", "PG_PASS"}
	if !reflect.DeepEqual(vars, want) {
		t.Fatalf("env vars = %v, want %v", vars, want)
	}
}

func TestSecretGuardRejectsSecretsAndUnsupportedSchemesWithoutLeaking(t *testing.T) {
	cases := []struct {
		name     string
		yaml     string
		secret   string
		wantErr  error
		wantTag  string
		wantPath string
	}{
		{
			name:     "plaintext authorization header",
			yaml:     "exporters:\n  otlphttp:\n    headers:\n      Authorization: Bearer super-secret-token-123\n",
			secret:   "super-secret-token-123",
			wantErr:  domain.ErrInvalidConfig,
			wantTag:  "BRANCH[G02-P04-VaultKMSSecretInjection]",
			wantPath: "exporters.otlphttp.headers.Authorization",
		},
		{
			name:     "hardcoded env default on sensitive key",
			yaml:     "extensions:\n  bearertokenauth:\n    token: ${env:OTLP_TOKEN:-hardcoded-fallback}\n",
			secret:   "hardcoded-fallback",
			wantErr:  domain.ErrInvalidConfig,
			wantTag:  "BRANCH[G02-P04-VaultKMSSecretInjection]",
			wantPath: "extensions.bearertokenauth.token",
		},
		{
			name:     "pem private key anywhere",
			yaml:     "exporters:\n  otlp:\n    tls:\n      key_pem: |\n        -----BEGIN RSA PRIVATE KEY-----\n        MIIEowIBAAKCAQEA\n",
			secret:   "MIIEowIBAAKCAQEA",
			wantErr:  domain.ErrInvalidConfig,
			wantTag:  "BRANCH[G02-P04-VaultKMSSecretInjection]",
			wantPath: "exporters.otlp.tls.key_pem",
		},
		{
			name:     "dsn plaintext password",
			yaml:     "exporters:\n  pg:\n    url: postgres://admin:my-secret-pass@localhost:5432/app\n",
			secret:   "my-secret-pass",
			wantErr:  domain.ErrInvalidConfig,
			wantTag:  "BRANCH[G02-P04-VaultKMSSecretInjection]",
			wantPath: "exporters.pg.url",
		},
		{
			name:     "disallowed file scheme",
			yaml:     "exporters:\n  otlp:\n    headers:\n      x-custom: ${file:/etc/passwd}\n",
			wantErr:  domain.ErrUnsupportedConfmapScheme,
			wantPath: "exporters.otlp.headers.x-custom",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewSecretGuard().Check(tc.yaml)
			if err == nil {
				t.Fatalf("expected error")
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want errors.Is(_, %v)", err, tc.wantErr)
			}
			if tc.wantTag != "" {
				var be *brancherr.BranchError
				if !errors.As(err, &be) || be.Tag != tc.wantTag {
					t.Fatalf("expected BranchError tag %q, got %v", tc.wantTag, err)
				}
			}
			if tc.wantPath != "" && !strings.Contains(err.Error(), tc.wantPath) {
				t.Fatalf("expected key path %q in %q", tc.wantPath, err.Error())
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error message leaked secret literal %q: %q", tc.secret, err.Error())
			}
		})
	}
}

func TestSecretGuardRejectsYAMLAliasBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString("receivers:\n  otlp:\n    a0: &a0 [\"x\", \"y\"]\n")
	for i := 1; i <= 25; i++ {
		b.WriteString("    a")
		b.WriteString(strconvItoa(i))
		b.WriteString(": &a")
		b.WriteString(strconvItoa(i))
		b.WriteString(" [*a")
		b.WriteString(strconvItoa(i - 1))
		b.WriteString(", *a")
		b.WriteString(strconvItoa(i - 1))
		b.WriteString("]\n")
	}
	_, err := NewSecretGuard().Check(b.String())
	if !errors.Is(err, domain.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for 25-level YAML alias bomb, got %v", err)
	}
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
