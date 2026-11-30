// Command opamp-probe is a real protocol client for isolated durability tests.
// It accepts credentials only on stdin and never prints them or raw errors.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/gorilla/websocket"
	"github.com/open-telemetry/opamp-go/protobufs"
	"google.golang.org/protobuf/proto"
)

const endpoint = "wss://127.0.0.1:38082/v1/opamp"

type input struct {
	Token string `json:"token"`
}

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "OpAMP durability probe failed")
		os.Exit(1)
	}
}

func run() error {
	if os.Getenv("DURABILITY_TEST_ENABLED") != "true" {
		return errors.New("isolated test activation required")
	}
	caPEM, err := os.ReadFile(os.Getenv("DURABILITY_FLEET_CA_FILE"))
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return errors.New("invalid CA")
	}
	dialer := websocket.Dialer{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, HandshakeTimeout: 5 * time.Second}
	reader := bufio.NewScanner(os.Stdin)
	if !reader.Scan() {
		return errors.New("missing input")
	}
	var request input
	if err := json.Unmarshal(reader.Bytes(), &request); err != nil || len(request.Token) < 32 {
		return errors.New("invalid input")
	}
	conn, status, err := connect(&dialer, request.Token)
	if err != nil || status != http.StatusSwitchingProtocols || conn == nil {
		return errors.New("initial handshake failed")
	}
	defer func() { _ = conn.Close() }()
	uid := make([]byte, 16)
	if _, err := rand.Read(uid); err != nil {
		return err
	}
	if err := message(conn, uid); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(os.Stdout, "READY")
	for reader.Scan() {
		switch reader.Text() {
		case "CHECK":
			if err := message(conn, uid); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(os.Stdout, "ACTIVE")
		case "REVOKED":
			if err := expectDisconnected(conn, uid); err != nil {
				return err
			}
			next, status, err := connect(&dialer, request.Token)
			if next != nil {
				_ = next.Close()
			}
			if err == nil || status != http.StatusUnauthorized {
				return errors.New("revoked credential reconnect not rejected with 401")
			}
			_, _ = fmt.Fprintln(os.Stdout, "REJECTED")
			return nil
		case "QUIT":
			return nil
		default:
			return errors.New("unknown probe command")
		}
	}
	return reader.Err()
}

func connect(dialer *websocket.Dialer, token string) (*websocket.Conn, int, error) {
	conn, response, err := dialer.Dial(endpoint, http.Header{"Authorization": []string{"Bearer " + token}})
	status := 0
	if response != nil {
		status = response.StatusCode
		_ = response.Body.Close()
	}
	return conn, status, err
}

// sendMessage uses the same native wire framing as the existing Fleet tests.
func sendMessage(conn *websocket.Conn, uid []byte) error {
	if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	payload, err := proto.Marshal(&protobufs.AgentToServer{InstanceUid: uid})
	if err != nil {
		return err
	}
	return conn.WriteMessage(websocket.BinaryMessage, append([]byte{0}, payload...))
}

func message(conn *websocket.Conn, uid []byte) error {
	if err := sendMessage(conn, uid); err != nil {
		return err
	}
	kind, reply, err := conn.ReadMessage()
	if err != nil {
		return err
	}
	var response protobufs.ServerToAgent
	if kind != websocket.BinaryMessage || len(reply) < 1 || reply[0] != 0 || proto.Unmarshal(reply[1:], &response) != nil || !bytes.Equal(uid, response.InstanceUid) {
		return errors.New("invalid OpAMP reply")
	}
	return nil
}

func expectDisconnected(conn *websocket.Conn, uid []byte) error {
	err := sendMessage(conn, uid)
	if err == nil {
		_, _, err = conn.ReadMessage()
	}
	if err == nil {
		return errors.New("revoked session received a response")
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return errors.New("revoked session timed out instead of disconnecting")
	}
	// A transport close alone is insufficient: the caller also verifies a 401
	// on reconnect and the positive control Agent remains connected.
	return nil
}
