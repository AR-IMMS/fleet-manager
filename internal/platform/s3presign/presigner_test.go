package s3presign

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPresignGetObject_MinIOPathStyleAndR2VirtualHost(t *testing.T) {
	fixed := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	minioSigner, err := NewPresigner(Options{
		Endpoint:        "http://minio:9000",
		PublicEndpoint:  "http://127.0.0.1:9000",
		Region:          "us-east-1",
		Bucket:          "ar-imms-artifacts",
		UsePathStyle:    true,
		AccessKeyID:     "minioadmin",
		SecretAccessKey: "minioadmin",
		PresignTTL:      15 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewPresigner minio: %v", err)
	}
	minioURL, err := minioSigner.PresignGetObject("releases/ar-imms-otelcol/0.4.0/linux/amd64/ar-imms-otelcol", fixed)
	if err != nil {
		t.Fatalf("PresignGetObject minio: %v", err)
	}
	parsedMinio, err := url.Parse(minioURL)
	if err != nil {
		t.Fatalf("parse minio url: %v", err)
	}
	if parsedMinio.Host != "127.0.0.1:9000" {
		t.Fatalf("expected public endpoint host 127.0.0.1:9000, got %q", parsedMinio.Host)
	}
	if !strings.HasPrefix(parsedMinio.Path, "/ar-imms-artifacts/releases/ar-imms-otelcol/") {
		t.Fatalf("expected path-style bucket prefix, got %q", parsedMinio.Path)
	}
	q := parsedMinio.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" || q.Get("X-Amz-Expires") != "900" || len(q.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("unexpected sigv4 query params: %v", q)
	}

	r2Signer, err := NewPresigner(Options{
		Endpoint:        "https://abc123.r2.cloudflarestorage.com",
		Region:          "auto",
		Bucket:          "ar-imms-artifacts",
		UsePathStyle:    false,
		AccessKeyID:     "r2key",
		SecretAccessKey: "r2secret",
	})
	if err != nil {
		t.Fatalf("NewPresigner r2: %v", err)
	}
	r2URL, err := r2Signer.PresignGetObject("releases/ar-imms-otelcol/0.4.0/windows/amd64/ar-imms-otelcol.exe", fixed)
	if err != nil {
		t.Fatalf("PresignGetObject r2: %v", err)
	}
	parsedR2, err := url.Parse(r2URL)
	if err != nil {
		t.Fatalf("parse r2 url: %v", err)
	}
	if parsedR2.Host != "ar-imms-artifacts.abc123.r2.cloudflarestorage.com" {
		t.Fatalf("expected virtual-hosted R2 host, got %q", parsedR2.Host)
	}
	if !strings.Contains(parsedR2.Query().Get("X-Amz-Credential"), "/auto/s3/aws4_request") {
		t.Fatalf("expected auto region in credential scope, got %q", parsedR2.Query().Get("X-Amz-Credential"))
	}
}
