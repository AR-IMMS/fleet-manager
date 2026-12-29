package opamp

import (
	"context"
	"io"
	"net"
	"testing"

	"github.com/gorilla/websocket"
)

func TestIsExpectedOpAMPReadClose(t *testing.T) {
	if isExpectedOpAMPReadClose(nil) {
		t.Fatal("nil error must not be treated as expected close")
	}
	for _, err := range []error{
		io.EOF,
		io.ErrUnexpectedEOF,
		net.ErrClosed,
		context.Canceled,
		&websocket.CloseError{Code: websocket.CloseNormalClosure},
		&websocket.CloseError{Code: websocket.CloseGoingAway},
		&websocket.CloseError{Code: websocket.CloseNoStatusReceived},
		&websocket.CloseError{Code: websocket.CloseAbnormalClosure},
	} {
		if !isExpectedOpAMPReadClose(err) {
			t.Fatalf("expected %v to be classified as normal close", err)
		}
	}
	if isExpectedOpAMPReadClose(&websocket.CloseError{Code: websocket.CloseProtocolError}) {
		t.Fatal("protocol error must still log as warning")
	}
}
