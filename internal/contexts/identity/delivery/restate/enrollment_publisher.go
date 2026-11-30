package restate

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

// EnrollmentPublisher authenticates Fleet events independently of Restate's
// signed delivery identity. The shared key itself never enters the journal.
type EnrollmentPublisher struct {
	endpoint string
	key      []byte
	client   *http.Client
}

// NewEnrollmentPublisher accepts only an explicit internal ingress origin.
func NewEnrollmentPublisher(origin, keyHex string) (*EnrollmentPublisher, error) {
	u, err := url.Parse(origin)
	key, keyErr := hex.DecodeString(keyHex)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || keyErr != nil || len(key) != 32 {
		return nil, errors.New("invalid enrollment publisher configuration")
	}
	return &EnrollmentPublisher{endpoint: strings.TrimRight(origin, "/") + "/FleetEnrollmentEventIngress/accept", key: key, client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// Publish submits an event durably. Repeated sends carry the same authenticated
// identity; consumers must still be idempotent beyond ingress retention.
func (p *EnrollmentPublisher) Publish(ctx context.Context, event domain.EnrollmentCompleted) (string, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return "", errors.New("encode enrollment event")
	}
	payload := base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, p.key)
	mac.Write([]byte("fleet-enrollment-v1:" + payload))
	signature := hex.EncodeToString(mac.Sum(nil))
	body, err := json.Marshal(map[string]string{"payload": payload, "signature": signature})
	if err != nil {
		return "", errors.New("encode enrollment envelope")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New("create enrollment submission")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return "", errors.New("enrollment submission unavailable")
	}
	defer func() { _ = res.Body.Close() }()
	var receipt struct {
		InvocationID string `json:"invocationId"`
		EventID      string `json:"eventId"`
		Accepted     bool   `json:"accepted"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&receipt) != nil || !strings.HasPrefix(receipt.InvocationID, "inv_") || !receipt.Accepted || receipt.EventID != event.EventID {
		return "", errors.New("enrollment submission not acknowledged")
	}
	return receipt.InvocationID, nil
}
