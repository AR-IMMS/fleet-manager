package http

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/usecase"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
)

type unlinkStoreFunc func(context.Context, port.UnlinkInstallationCommand) error

func (f unlinkStoreFunc) UnlinkInstallation(ctx context.Context, c port.UnlinkInstallationCommand) error {
	return f(ctx, c)
}

// TestTechnicalUnlinkHTTP checks authentication, strict decoding, fencing DTOs
// and error propagation without weakening the application boundary.
func TestTechnicalUnlinkHTTP(t *testing.T) {
	const valid = `{"schema_version":1,"operation_id":"op","agent_id":"agent","expected_binding_id":"binding","gate_version":2}`
	for _, tc := range []struct {
		name, cn, header, body string
		verified               bool
		err                    error
		status                 int
		calls                  int
	}{
		{"success", "core", "op", valid, true, nil, 204, 1},
		{"unauthenticated", "", "op", valid, false, nil, 401, 0},
		{"unverified", "core", "op", valid, false, nil, 401, 0},
		{"wrong-principal", "ingress", "op", valid, true, nil, 401, 0},
		{"missing-operation-header", "core", "", valid, true, nil, 400, 0},
		{"wrong-operation", "core", "other", valid, true, nil, 400, 0},
		{"bad-json", "core", "op", "{", true, nil, 400, 0},
		{"extra-field", "core", "op", strings.TrimSuffix(valid, "}") + `,"extra":true}`, true, nil, 400, 0},
		{"trailing-json", "core", "op", valid + ` {}`, true, nil, 400, 0},
		{"oversized", "core", "op", strings.Repeat(" ", maxEnrollmentRequestBytes+1) + valid, true, nil, 400, 0},
		{"missing-binding", "core", "op", strings.Replace(valid, `"expected_binding_id":"binding"`, `"expected_binding_id":""`, 1), true, nil, 400, 0},
		{"wrong-schema", "core", "op", strings.Replace(valid, `"schema_version":1`, `"schema_version":2`, 1), true, nil, 400, 0},
		{"invalid-version", "core", "op", strings.Replace(valid, `"gate_version":2`, `"gate_version":0`, 1), true, nil, 400, 0},
		{"conflict", "core", "op", valid, true, domain.ErrEnrollmentConflict, 409, 1},
		{"missing", "core", "op", valid, true, domain.ErrEnrollmentNotFound, 404, 1},
		{"unavailable", "core", "op", valid, true, domain.ErrEnrollmentUnavailable, 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			deps := enrollmentTestUseCases(&httpEnrollmentStore{})
			deps.Unlink = usecase.UnlinkInstallationUseCase{Store: unlinkStoreFunc(func(_ context.Context, c port.UnlinkInstallationCommand) error {
				calls++
				if c != (port.UnlinkInstallationCommand{OperationID: "op", NodeID: "node", AgentID: "agent", ExpectedBindingID: "binding", GateVersion: 2}) {
					t.Fatalf("wrong command: %+v", c)
				}
				return tc.err
			})}
			handler, err := NewEnrollmentRoutes(&deps, "core")
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/node/unlink", strings.NewReader(tc.body))
			r.Header.Set("X-ARIMMS-Operation-Id", tc.header)
			cert := &x509.Certificate{Subject: pkix.Name{CommonName: tc.cn}}
			r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
			if tc.verified {
				r.TLS.VerifiedChains = [][]*x509.Certificate{{cert}}
			}
			w := httptest.NewRecorder()
			newEnrollmentRouter(handler).ServeHTTP(w, r)
			if w.Code != tc.status || calls != tc.calls {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, calls, w.Body.String())
			}
		})
	}
}
