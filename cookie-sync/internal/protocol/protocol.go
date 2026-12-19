// Package protocol implements the Native Messaging framing (4-byte
// little-endian length prefix + JSON) and the request/response envelopes
// exchanged between the extension and the host binary.
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"ytvault/cookie-sync/internal/model"
)

const (
	// HostName is the native messaging host identifier registered by the
	// install scripts and used by the extension.
	HostName = "com.cookiesync.host"

	// MaxMessageSize bounds the request accepted from the browser. Chrome
	// allows up to 64 MiB, but a cookie export is orders of magnitude
	// smaller; the cap protects memory from a malformed length prefix.
	MaxMessageSize = 8 << 20

	// maxReplySize keeps the response below the browser's 1 MiB host-to-app
	// limit.
	maxReplySize = 1 << 20
)

var (
	// ErrMessageTooLarge means the declared message length exceeds the cap.
	ErrMessageTooLarge = errors.New("native message exceeds size limit")
	// ErrEmptyMessage means the length prefix was zero.
	ErrEmptyMessage = errors.New("empty native message")
)

// Request is the JSON payload sent by the extension.
type Request struct {
	Source     string         `json:"source,omitempty"`
	ProfileTag string         `json:"profile_tag,omitempty"`
	Cookies    []model.Cookie `json:"cookies"`
}

// Response is the sanitized status sent back to the extension. It never
// contains cookie values.
type Response struct {
	OK                 bool     `json:"ok"`
	Status             string   `json:"status"`
	CookieCount        int      `json:"cookie_count"`
	AuthCookiesMatched []string `json:"auth_cookies_matched"`
	ErrorCode          string   `json:"error_code,omitempty"`
	Message            string   `json:"message,omitempty"`
}

// ReadMessage reads one length-prefixed JSON message from r.
func ReadMessage(r io.Reader) ([]byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return nil, fmt.Errorf("read message length: %w", err)
	}
	n := binary.LittleEndian.Uint32(length[:])
	if n == 0 {
		return nil, ErrEmptyMessage
	}
	if n > MaxMessageSize {
		return nil, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, fmt.Errorf("read message body: %w", err)
	}
	return payload, nil
}

// WriteMessage writes v as one length-prefixed JSON message to w.
func WriteMessage(w io.Writer, v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal message: %w", err)
	}
	if len(payload) > maxReplySize {
		return fmt.Errorf("reply exceeds size limit: %d bytes", len(payload))
	}
	var length [4]byte
	binary.LittleEndian.PutUint32(length[:], uint32(len(payload)))
	if err := writeFull(w, length[:]); err != nil {
		return fmt.Errorf("write message length: %w", err)
	}
	if err := writeFull(w, payload); err != nil {
		return fmt.Errorf("write message body: %w", err)
	}
	return nil
}

func writeFull(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// DecodeRequest decodes a JSON request payload.
func DecodeRequest(payload []byte) (Request, error) {
	var req Request
	if err := json.Unmarshal(payload, &req); err != nil {
		return Request{}, fmt.Errorf("decode request: %w", err)
	}
	return req, nil
}
