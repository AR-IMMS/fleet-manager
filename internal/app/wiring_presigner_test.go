package app

import (
	"net/url"
	"testing"
	"time"

	opsport "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/platform/s3presign"
)

func TestS3PresignerSatisfiesOperationsArtifactPresigner(t *testing.T) {
	signer, err := s3presign.NewPresigner(s3presign.Options{
		Endpoint:        "http://127.0.0.1:9000",
		PublicEndpoint:  "https://artifacts.example.test",
		Region:          "us-east-1",
		Bucket:          "fleet-artifacts",
		UsePathStyle:    true,
		AccessKeyID:     "test-access-key",
		SecretAccessKey: "test-secret-key",
		PresignTTL:      5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewPresigner: %v", err)
	}

	var presigner opsport.ArtifactPresigner = signer
	signed, err := presigner.PresignGetObject("releases/v0.2.3/otelcol.tar.gz", time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("PresignGetObject: %v", err)
	}
	parsed, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse signed URL: %v", err)
	}
	if parsed.Host != "artifacts.example.test" {
		t.Fatalf("expected public endpoint host, got %q", parsed.Host)
	}
	if parsed.Query().Get("X-Amz-Signature") == "" {
		t.Fatalf("expected SigV4 signature query parameter in %q", signed)
	}
}
