package api

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestRoutesSetsSecurityHeaders(t *testing.T) {
	app := newTestApp(t)

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)

	want := map[string]string{
		"Content-Security-Policy":    contentSecurityPolicy,
		"X-Content-Type-Options":     "nosniff",
		"X-Frame-Options":            "DENY",
		"Referrer-Policy":            "strict-origin-when-cross-origin",
		"Cross-Origin-Opener-Policy": "same-origin",
	}
	for header, value := range want {
		if got := w.Header().Get(header); got != value {
			t.Errorf("%s = %q, want %q", header, got, value)
		}
	}
}

func TestContentSecurityPolicyLocksDownOrigins(t *testing.T) {
	for _, directive := range []string{
		"default-src 'self'",
		"frame-ancestors 'none'",
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self'",
		"connect-src 'self'",
	} {
		if !strings.Contains(contentSecurityPolicy, directive) {
			t.Errorf("CSP missing %q; got %q", directive, contentSecurityPolicy)
		}
	}

	// The UI must not be able to load or phone out to arbitrary origins.
	for _, forbidden := range []string{"connect-src *", "frame-src *", "default-src *"} {
		if strings.Contains(contentSecurityPolicy, forbidden) {
			t.Errorf("CSP contains %q; got %q", forbidden, contentSecurityPolicy)
		}
	}
}

func TestRequestLogCannotBeForged(t *testing.T) {
	buf := &syncBuffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(log.Writer()) })

	app := newTestApp(t)
	// The HTTP server percent-decodes the request target, so this path
	// carries a real newline into the log.
	req := httptest.NewRequest(http.MethodGet, "/healthz%0A[ERROR]forged", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)

	out := buf.String()
	if strings.Contains(out, "\n[ERROR]") {
		t.Errorf("log entry was forged: %q", out)
	}
	if !strings.Contains(out, "healthz") {
		t.Errorf("log entry does not carry the path: %q", out)
	}
}

// syncBuffer is a bytes.Buffer that is safe to write from several
// goroutines, which the log package does.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
