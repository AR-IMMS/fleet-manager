package restate

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

func TestEnrollmentPublisherAcknowledgement(t *testing.T) {
	key := strings.Repeat("ab", 32)
	event := domain.EnrollmentCompleted{EventID: "enrollment:invitation-1", EventType: "fleet.enrollment.completed", SchemaVersion: 1}
	for _, test := range []struct {
		name    string
		status  int
		receipt string
		ok      bool
	}{
		{"accepted", 200, `{"accepted":true,"eventId":"enrollment:invitation-1","invocationId":"inv_example"}`, true},
		{"wrong event", 200, `{"accepted":true,"eventId":"other","invocationId":"inv_example"}`, false},
		{"missing acknowledgement", 200, `{}`, false},
		{"unavailable", 503, `{}`, false},
		{"forbidden", 403, `{}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/FleetEnrollmentEventIngress/accept" || r.Method != "POST" {
					t.Error("wrong target")
				}
				var envelope map[string]string
				if json.NewDecoder(r.Body).Decode(&envelope) != nil {
					t.Error("invalid envelope")
				}
				raw, _ := hex.DecodeString(key)
				mac := hmac.New(sha256.New, raw)
				mac.Write([]byte("fleet-enrollment-v1:" + envelope["payload"]))
				if hex.EncodeToString(mac.Sum(nil)) != envelope["signature"] {
					t.Error("invalid signature")
				}
				payload, _ := base64.RawURLEncoding.DecodeString(envelope["payload"])
				var decoded domain.EnrollmentCompleted
				if json.Unmarshal(payload, &decoded) != nil || decoded.EventID != event.EventID {
					t.Error("wrong event")
				}
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.receipt))
			}))
			defer server.Close()
			publisher, err := NewEnrollmentPublisher(server.URL, key)
			if err != nil {
				t.Fatal(err)
			}
			invocation, err := publisher.Publish(context.Background(), event)
			if (err == nil) != test.ok || (test.ok && invocation != "inv_example") {
				t.Fatal("unexpected acknowledgement")
			}
		})
	}
}

// A lost receipt must not change the immutable payload on redelivery.
func TestEnrollmentPublisherLostReceiptRedelivery(t *testing.T) {
	key := strings.Repeat("ab", 32)
	event := domain.EnrollmentCompleted{EventID: "enrollment:invitation-1", EventType: "fleet.enrollment.completed", SchemaVersion: 1}
	var first map[string]string
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var envelope map[string]string
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
			t.Error(err)
			return
		}
		calls++
		if calls == 1 {
			first = envelope
			w.WriteHeader(503)
			return
		}
		if first["payload"] != envelope["payload"] || first["signature"] != envelope["signature"] {
			t.Error("redelivery changed event identity")
		}
		_, _ = w.Write([]byte(`{"accepted":true,"eventId":"enrollment:invitation-1","invocationId":"inv_example"}`))
	}))
	defer server.Close()
	publisher, err := NewEnrollmentPublisher(server.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publisher.Publish(context.Background(), event); err == nil {
		t.Fatal("missing receipt accepted")
	}
	if id, err := publisher.Publish(context.Background(), event); err != nil || id != "inv_example" {
		t.Fatalf("redelivery: %q %v", id, err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
}
