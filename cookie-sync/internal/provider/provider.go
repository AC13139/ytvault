// Package provider abstracts where cookie snapshots come from. v1 ships the
// native-messaging bridge (used by the browser) and a file provider (used by
// fixtures and dry-run checks). v2 providers (e.g. Safari binarycookies) can
// implement the same interface.
package provider

import (
	"context"

	"ytvault/cookie-sync/internal/model"
)

// Result is one exported cookie snapshot with its provenance.
type Result struct {
	Source     string
	ProfileTag string
	Cookies    []model.Cookie
}

// Provider fetches a cookie snapshot.
type Provider interface {
	Fetch(ctx context.Context) (Result, error)
}
