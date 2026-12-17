// Package s3presign generates AWS Signature V4 pre-signed GET URLs for S3-compatible
// artifact stores (local MinIO and production Cloudflare R2) using the Go standard library.
package s3presign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	defaultPresignTTL   = 15 * time.Minute
	maxPresignTTL       = 7 * 24 * time.Hour
	defaultRegion       = "us-east-1"
	unsignedPayloadHash = "UNSIGNED-PAYLOAD"
	sigV4Algorithm      = "AWS4-HMAC-SHA256"
	amzDateLayout       = "20060102T150405Z"
	amzShortDateLayout  = "20060102"
)

// Options configures an S3-compatible SigV4 GET URL presigner (MinIO or Cloudflare R2).
type Options struct {
	Endpoint        string
	PublicEndpoint  string
	Region          string
	Bucket          string
	UsePathStyle    bool
	AccessKeyID     string
	SecretAccessKey string
	PresignTTL      time.Duration
}

// Presigner signs temporary GET URLs for private objects in MinIO / Cloudflare R2.
type Presigner struct {
	baseURL         *url.URL
	region          string
	bucket          string
	usePathStyle    bool
	accessKeyID     string
	secretAccessKey string
	ttl             time.Duration
}

// NewPresigner validates options and returns a SigV4 GET presigner, or nil if unconfigured.
func NewPresigner(opts Options) (*Presigner, error) {
	bucket := strings.TrimSpace(opts.Bucket)
	rawEndpoint := strings.TrimSpace(opts.PublicEndpoint)
	if rawEndpoint == "" {
		rawEndpoint = strings.TrimSpace(opts.Endpoint)
	}
	accessKey := strings.TrimSpace(opts.AccessKeyID)
	secretKey := strings.TrimSpace(opts.SecretAccessKey)
	if rawEndpoint == "" && bucket == "" && accessKey == "" && secretKey == "" {
		return nil, nil
	}
	if rawEndpoint == "" || bucket == "" || accessKey == "" || secretKey == "" {
		return nil, errors.New("incomplete s3 artifacts configuration: endpoint, bucket, access_key_id, and secret_access_key are required")
	}
	parsed, err := url.Parse(rawEndpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid artifacts endpoint %q", rawEndpoint)
	}
	region := strings.TrimSpace(opts.Region)
	if region == "" {
		region = defaultRegion
	}
	ttl := opts.PresignTTL
	if ttl <= 0 {
		ttl = defaultPresignTTL
	}
	if ttl > maxPresignTTL {
		ttl = maxPresignTTL
	}
	return &Presigner{
		baseURL:         parsed,
		region:          region,
		bucket:          bucket,
		usePathStyle:    opts.UsePathStyle,
		accessKeyID:     accessKey,
		secretAccessKey: secretKey,
		ttl:             ttl,
	}, nil
}

// PresignGetObject creates a temporary SigV4 pre-signed GET URL for objectKey.
func (p *Presigner) PresignGetObject(objectKey string, now time.Time) (string, error) {
	if p == nil {
		return "", errors.New("artifact presigner is not configured")
	}
	cleanKey := strings.TrimLeft(strings.TrimSpace(objectKey), "/")
	if cleanKey == "" {
		return "", errors.New("object key is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	host := p.baseURL.Host
	basePath := strings.TrimRight(p.baseURL.Path, "/")
	var reqPath string
	if p.usePathStyle {
		reqPath = basePath + "/" + encodePathSegments(p.bucket) + "/" + encodePathSegments(cleanKey)
	} else {
		host = p.bucket + "." + p.baseURL.Host
		reqPath = basePath + "/" + encodePathSegments(cleanKey)
	}
	if !strings.HasPrefix(reqPath, "/") {
		reqPath = "/" + reqPath
	}

	shortDate := now.Format(amzShortDateLayout)
	amzDate := now.Format(amzDateLayout)
	credentialScope := fmt.Sprintf("%s/%s/s3/aws4_request", shortDate, p.region)
	expiresSeconds := int64(p.ttl.Seconds())
	if expiresSeconds < 1 {
		expiresSeconds = 1
	}

	queryParams := map[string]string{
		"X-Amz-Algorithm":     sigV4Algorithm,
		"X-Amz-Credential":    p.accessKeyID + "/" + credentialScope,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       fmt.Sprintf("%d", expiresSeconds),
		"X-Amz-SignedHeaders": "host",
	}
	canonicalQuery := encodeSortedQuery(queryParams)
	canonicalHeaders := "host:" + strings.ToLower(host) + "\n"
	canonicalRequest := strings.Join([]string{
		"GET",
		reqPath,
		canonicalQuery,
		canonicalHeaders,
		"host",
		unsignedPayloadHash,
	}, "\n")

	sum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		sigV4Algorithm,
		amzDate,
		credentialScope,
		hex.EncodeToString(sum[:]),
	}, "\n")

	signingKey := deriveSigningKey(p.secretAccessKey, shortDate, p.region, "s3")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	return fmt.Sprintf("%s://%s%s?%s&X-Amz-Signature=%s", p.baseURL.Scheme, host, reqPath, canonicalQuery, signature), nil
}

func deriveSigningKey(secret, shortDate, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), shortDate)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func encodeSortedQuery(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, awsPercentEncode(k)+"="+awsPercentEncode(params[k]))
	}
	return strings.Join(parts, "&")
}

func encodePathSegments(raw string) string {
	segs := strings.Split(raw, "/")
	for i, seg := range segs {
		segs[i] = awsPercentEncode(seg)
	}
	return strings.Join(segs, "/")
}

func awsPercentEncode(s string) string {
	escaped := url.QueryEscape(s)
	escaped = strings.ReplaceAll(escaped, "+", "%20")
	escaped = strings.ReplaceAll(escaped, "*", "%2A")
	escaped = strings.ReplaceAll(escaped, "%7E", "~")
	return escaped
}
