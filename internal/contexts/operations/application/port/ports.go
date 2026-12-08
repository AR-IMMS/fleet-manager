// Package port defines outbound application boundaries for live snapshot and preview operations.
package port

import "context"

// CustomMessageClient sends bounded synchronous request/reply frames over OpAMP CustomMessage.
type CustomMessageClient interface {
	SendCustomMessage(ctx context.Context, agentID, capability, msgType, correlationID string, payload []byte) (responseData []byte, err error)
}

// PreviewExecutor runs draft processors inside a zero-network ephemeral ar-imms-otelcol sandbox.
type PreviewExecutor interface {
	Execute(ctx context.Context, signal string, snapshotItems []string, draftProcessorYAML string) (afterItems []string, warnings []string, err error)
}
