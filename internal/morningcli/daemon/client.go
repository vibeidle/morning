package daemon

import (
	"bytes"
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"syscall"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/pkg/errors"
)

// maxResponseBytes limits IPC response reads. A successful platform page envelope can reach 4 MiB;
// the daemon adds an IPC envelope and fromBackup marker, so allow extra space while keeping the response bounded.
const maxResponseBytes = 8 << 20

// request sends an HTTP request with a protocol header over a Unix socket.
// A mismatched protocol version takes precedence over any success or error in the response body.
func request(ctx context.Context, home, method, path string, body any) (*ipc.Envelope, error) {
	socket := SocketPath(home)
	if err := validateSocketPath(home); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(socket); stderrors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotRunning
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, errors.ErrInternal.Wrap(err, "Cannot encode the daemon request")
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, reader)
	if err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Cannot construct the daemon request")
	}
	req.Header.Set(ipc.Header, ipc.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		if isNotRunning(err) {
			return nil, ErrNotRunning
		}
		if stderrors.Is(err, context.Canceled) {
			return nil, errors.ErrCanceled
		}
		if stderrors.Is(err, context.DeadlineExceeded) {
			return nil, errors.ErrDeadlineExceeded.New("The daemon did not answer within the IPC timeout")
		}
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot reach the daemon over its Unix socket")
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, errors.ErrUnavailable.Wrap(err, "Cannot read the daemon response")
	}
	if resp.Header.Get(ipc.Header) != ipc.Version {
		return nil, ErrProtocolMismatch
	}
	var envelope ipc.Envelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, errors.ErrInternal.New("The daemon returned an invalid IPC response")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || envelope.Code != 0 {
		return &envelope, remoteError(resp.StatusCode, envelope)
	}
	return &envelope, nil
}

// probe reads local-ready status to confirm readiness for start and exit for stop.
func probe(ctx context.Context, home string) (*ipc.Health, error) {
	envelope, err := request(ctx, home, http.MethodGet, "/health", nil)
	if err != nil {
		return nil, err
	}
	var health ipc.Health
	if err := unmarshalData(envelope, &health); err != nil {
		return nil, err
	}
	return &health, nil
}

func unmarshalData(envelope *ipc.Envelope, target any) error {
	if len(envelope.Data) == 0 {
		return errors.ErrInternal.New("The daemon response did not include data")
	}
	if err := json.Unmarshal(envelope.Data, target); err != nil {
		return errors.ErrInternal.New("The daemon returned data in an unexpected shape")
	}
	return nil
}

// isNotRunning recognizes expected dial failures indicating no daemon; other network errors remain unavailable.
func isNotRunning(err error) bool {
	return stderrors.Is(err, fs.ErrNotExist) ||
		stderrors.Is(err, syscall.ENOENT) ||
		isConnRefused(err) ||
		stderrors.Is(err, net.ErrClosed)
}

// remoteError treats non-protocol HTTP 400 responses as invalid arguments, not retryable failures.
func remoteError(status int, envelope ipc.Envelope) error {
	if envelope.ErrorCode == errors.Describe(ErrProtocolMismatch).Code {
		return ErrProtocolMismatch
	}
	definition := errors.ErrUnavailable
	switch status {
	case http.StatusNotImplemented:
		return ErrNotImplemented
	case http.StatusBadRequest:
		definition = errors.ErrInvalidArgument
	}
	if envelope.ErrorCode == errors.Describe(definition).Code {
		return definition.New(envelope.Detail)
	}
	if envelope.Message == "" {
		if status == http.StatusBadRequest {
			return definition.New("The daemon rejected the request arguments")
		}
		return errors.ErrUnavailable.Newf("The daemon returned HTTP %d", status)
	}
	return definition.New(envelope.Message)
}

// BrowserAddress reads the loopback address of the running service's Web console over the
// control socket, or the reason HTTP is not listening.
func BrowserAddress(ctx context.Context, home string) (string, error) {
	envelope, err := request(ctx, home, http.MethodGet, "/v1/browser-address", nil)
	if err != nil {
		return "", err
	}
	var address ipc.BrowserAddress
	err = unmarshalData(envelope, &address)
	return address.URL, err
}
