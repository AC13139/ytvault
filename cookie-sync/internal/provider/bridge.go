package provider

import (
	"context"
	"fmt"
	"io"

	"ytvault/cookie-sync/internal/protocol"
)

// Bridge reads a single Native Messaging request from a reader (normally
// stdin) when the browser launches the host.
type Bridge struct {
	Reader io.Reader
}

// Fetch implements Provider by reading one length-prefixed JSON message.
func (b Bridge) Fetch(_ context.Context) (Result, error) {
	payload, err := protocol.ReadMessage(b.Reader)
	if err != nil {
		return Result{}, err
	}
	req, err := protocol.DecodeRequest(payload)
	if err != nil {
		return Result{}, err
	}
	return Result{
		Source:     req.Source,
		ProfileTag: req.ProfileTag,
		Cookies:    req.Cookies,
	}, nil
}

// File reads a plain JSON request envelope from a fixture file, bypassing
// Native Messaging framing. It is intended for --dry-run and tests.
type File struct {
	Path string
}

// Fetch implements Provider by reading Path.
func (f File) Fetch(_ context.Context) (Result, error) {
	payload, err := readFixture(f.Path)
	if err != nil {
		return Result{}, err
	}
	req, err := protocol.DecodeRequest(payload)
	if err != nil {
		return Result{}, fmt.Errorf("fixture %s: %w", f.Path, err)
	}
	return Result{
		Source:     req.Source,
		ProfileTag: req.ProfileTag,
		Cookies:    req.Cookies,
	}, nil
}
