package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultRPCDialTimeout = 2 * time.Second
	defaultRPCCallTimeout = 70 * time.Second
)

// RPCClient executes JSON-RPC 2.0 requests against herdr-core.
type RPCClient interface {
	Call(ctx context.Context, method string, params any, result any) error
}

// RPCError represents a structured JSON-RPC error returned by herdr-core.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Kind    string `json:"kind,omitempty"`
}

func (e *RPCError) Error() string {
	if e.Kind != "" && e.Kind != e.Message {
		return fmt.Sprintf("herdr rpc error (%s, code %d): %s", e.Kind, e.Code, e.Message)
	}
	if e.Kind != "" {
		return fmt.Sprintf("herdr rpc error (%s, code %d)", e.Kind, e.Code)
	}
	return fmt.Sprintf("herdr rpc error (code %d): %s", e.Code, e.Message)
}

// UnixRPCClient speaks newline-delimited JSON-RPC 2.0 over herdr-core's Unix domain socket.
type UnixRPCClient struct {
	socketPath  string
	dialTimeout time.Duration
	nextID      atomic.Int64
}

// NewUnixRPCClient constructs a Unix socket JSON-RPC 2.0 client for the given socket path.
func NewUnixRPCClient(socketPath string) *UnixRPCClient {
	return &UnixRPCClient{
		socketPath:  socketPath,
		dialTimeout: defaultRPCDialTimeout,
	}
}

// ResolveSocketPath returns the herdr-core Unix socket path from HC_SOCKET, or
// <stateDir>/herdr-core/<session>/<session>.sock using HC_SESSION (default "default").
func ResolveSocketPath() string {
	if sock := strings.TrimSpace(os.Getenv("HC_SOCKET")); sock != "" {
		return sock
	}

	session := strings.TrimSpace(os.Getenv("HC_SESSION"))
	if session == "" {
		session = "default"
	}

	stateBase := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	if stateBase == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		stateBase = filepath.Join(home, ".local", "state")
	}

	return filepath.Join(stateBase, "herdr-core", session, session+".sock")
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcErrorPayload struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Kind string `json:"kind"`
	} `json:"data"`
}

type rpcResponse struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *int64           `json:"id"`
	Result  json.RawMessage  `json:"result"`
	Error   *rpcErrorPayload `json:"error"`
}

// Call dials the Unix socket, sends a single JSON-RPC 2.0 request, and decodes its response.
func (c *UnixRPCClient) Call(ctx context.Context, method string, params any, result any) error {
	if c == nil || strings.TrimSpace(c.socketPath) == "" {
		return fmt.Errorf("herdr rpc: socket path is empty")
	}

	dialTimeout := c.dialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultRPCDialTimeout
	}

	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return fmt.Errorf("herdr rpc dial %s: %w", c.socketPath, err)
	}
	defer conn.Close()

	// Unblock reads immediately if the caller cancels the context.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(defaultRPCCallTimeout))
	}

	reqID := c.nextID.Add(1)
	if params == nil {
		params = map[string]any{}
	}
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      reqID,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return fmt.Errorf("herdr rpc marshal %s: %w", method, err)
	}
	payload = append(payload, '\n')

	if _, err := conn.Write(payload); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("herdr rpc write %s: %w", method, err)
	}

	scanner := bufio.NewScanner(conn)
	// Allow large terminal list / screen read payloads (up to 16 MiB).
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			return fmt.Errorf("herdr rpc unmarshal response for %s: %w", method, err)
		}
		// Skip unsolicited notifications until we receive our matching reply ID.
		if resp.ID == nil || *resp.ID != reqID {
			continue
		}
		if resp.Error != nil {
			return &RPCError{
				Code:    resp.Error.Code,
				Message: resp.Error.Message,
				Kind:    resp.Error.Data.Kind,
			}
		}
		if result != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
			if err := json.Unmarshal(resp.Result, result); err != nil {
				return fmt.Errorf("herdr rpc decode result for %s: %w", method, err)
			}
		}
		return nil
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("herdr rpc read %s: %w", method, err)
	}
	return fmt.Errorf("herdr rpc read %s: unexpected EOF", method)
}

func isRPCProtocolError(err error) bool {
	var rpcErr *RPCError
	return errors.As(err, &rpcErr)
}

func isErrorKind(err error, kind string) bool {
	if err == nil {
		return false
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Kind == kind || rpcErr.Message == kind
	}
	return strings.Contains(err.Error(), kind)
}

func isNotFoundError(err error) bool {
	return isErrorKind(err, "not_found")
}

func isNameTakenError(err error) bool {
	return isErrorKind(err, "name_taken")
}

func isLiveError(err error) bool {
	return isErrorKind(err, "live")
}

func isFinishedError(err error) bool {
	return isErrorKind(err, "finished")
}
