package restate

import (
	"errors"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/identity/domain"
	sdk "github.com/restatedev/sdk-go"
)

// invalidRequest reports a deterministic delivery validation failure.
func invalidRequest() error {
	return sdk.ToTerminalError(errors.New("invalid lifecycle request"), sdk.WithErrorCode(400))
}

// mapError classifies only known business failures as terminal. Unknown errors
// may hide an ambiguous commit; retry with the original fence instead of
// falsely claiming rollback. Never forward driver diagnostics or credentials.
func mapError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, domain.ErrEnrollmentConflict):
		return sdk.ToTerminalError(errors.New("lifecycle conflict"), sdk.WithErrorCode(409))
	case errors.Is(err, domain.ErrEnrollmentNotFound):
		return sdk.ToTerminalError(errors.New("lifecycle target not found"), sdk.WithErrorCode(404))
	default:
		return errors.New("lifecycle execution unavailable")
	}
}
