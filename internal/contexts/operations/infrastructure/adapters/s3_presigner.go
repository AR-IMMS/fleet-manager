package adapters

import (
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/platform/s3presign"
)

// S3ArtifactPresigner adapts platform s3presign.Presigner to operations port.ArtifactPresigner.
type S3ArtifactPresigner struct {
	Signer *s3presign.Presigner
}

// PresignGetObject signs a temporary GET URL for MinIO or Cloudflare R2 object keys.
func (a S3ArtifactPresigner) PresignGetObject(objectKey string, now time.Time) (string, error) {
	return a.Signer.PresignGetObject(objectKey, now)
}
