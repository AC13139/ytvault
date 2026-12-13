package netguard

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

const defaultTestTimeout = 5 * time.Second

func TestIsPublicIP(t *testing.T) {
	tests := []struct {
		ip     string
		public bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"2606:4700:4700::1111", true},
		{"127.0.0.1", false},
		{"127.10.20.30", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"169.254.169.254", false}, // cloud metadata
		{"0.0.0.0", false},
		{"100.64.0.1", false}, // CGNAT
		{"::1", false},
		{"::", false},
		{"fc00::1", false}, // unique local
		{"fe80::1", false}, // link local
		{"::ffff:127.0.0.1", false},
		{"::ffff:10.0.0.1", false},
		// Tunnel addresses reach the IPv4 address they embed.
		{"64:ff9b::a9fe:a9fe", false},          // NAT64 to 169.254.169.254
		{"64:ff9b::7f00:1", false},             // NAT64 to 127.0.0.1
		{"64:ff9b::808:808", true},             // NAT64 to 8.8.8.8
		{"2002:a9fe:a9fe::1", false},           // 6to4 to 169.254.169.254
		{"2002:0808:0808::1", true},            // 6to4 to 8.8.8.8
		{"2001:0:ce49:7601::5601:5601", false}, // Teredo to 169.254.169.254
		{"2001:0:ce49:7601::f7f7:f7f7", true},  // Teredo to 8.8.8.8
	}
	for _, tt := range tests {
		ip := net.ParseIP(tt.ip)
		if ip == nil {
			t.Fatalf("bad test address %q", tt.ip)
		}
		if got := IsPublicIP(ip); got != tt.public {
			t.Errorf("IsPublicIP(%s) = %v, want %v", tt.ip, got, tt.public)
		}
	}
}

func TestValidateURLRejectsInternalAddresses(t *testing.T) {
	tests := []string{
		"http://127.0.0.1/",
		"https://127.0.0.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://0.0.0.0/latest/meta-data/",
		"http://[::]/",
		"http://[::1]/",
		"http://10.0.0.5/",
		"http://192.168.0.1/",
		"http://localhost:8080/",
	}
	for _, raw := range tests {
		err := ValidateURL(raw)
		if err == nil {
			t.Errorf("ValidateURL(%q) = nil, want an error", raw)
			continue
		}
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("ValidateURL(%q) = %v, want ErrBlocked", raw, err)
		}
	}
}

func TestValidateURLRejectsNonHTTPSchemes(t *testing.T) {
	for _, raw := range []string{"ftp://example.com/x", "file:///etc/passwd", "gopher://example.com"} {
		if err := ValidateURL(raw); err == nil {
			t.Errorf("ValidateURL(%q) = nil, want an error", raw)
		}
	}
}

func TestValidateURLTagsMalformedURLs(t *testing.T) {
	// A malformed URL is the caller's mistake, so it has to be told apart
	// from a host that cannot be reached.
	for _, raw := range []string{
		"https://example.com%zz/x",
		"https:///x",
		"ftp://example.com/x",
		"file:///etc/passwd",
	} {
		err := ValidateURL(raw)
		if err == nil {
			t.Errorf("ValidateURL(%q) = nil, want an error", raw)
			continue
		}
		if !errors.Is(err, ErrInvalidURL) {
			t.Errorf("ValidateURL(%q) = %v, want ErrInvalidURL", raw, err)
		}
	}
}

func TestValidateURLAcceptsPublicAddress(t *testing.T) {
	if err := ValidateURL("https://8.8.8.8/"); err != nil {
		t.Errorf("ValidateURL(public) = %v, want nil", err)
	}
}

func TestClientRefusesToDialLoopback(t *testing.T) {
	client := Client(defaultTestTimeout, 3)

	// A server on loopback must be unreachable through the guard.
	resp, err := client.Get("http://127.0.0.1:1/")
	if err == nil {
		resp.Body.Close()
		t.Fatal("request to loopback succeeded, want it blocked")
	}
	if !errors.Is(err, ErrBlocked) {
		t.Errorf("error = %v, want ErrBlocked", err)
	}
}

func TestFetchableURLShape(t *testing.T) {
	accepted := []string{
		"https://img.youtube.com/vi/dQw4w9WgXcQ/maxresdefault.jpg",
		"https://i.ytimg.com/vi/dQw4w9WgXcQ/hqdefault.jpg?sqp=abc&rs=def",
		"http://192.0.2.1/poster.jpg",
		"https://[2606:4700:4700::1111]/poster.jpg",
		"https://example.com:8443/poster.jpg",
		"https://example.com/poster.jpg",
		"https://example.com/poster%20name.jpg",
	}
	for _, raw := range accepted {
		if !fetchableURL.MatchString(raw) {
			t.Errorf("fetchableURL.MatchString(%q) = false, want true", raw)
		}
	}

	// Shapes that make URL parsers disagree, or that point somewhere else.
	rejected := []string{
		"ftp://example.com/x",
		"file:///etc/passwd",
		"example.com/x",
		"https://",
		"https://user:pass@example.com/",
		"https://example.com/a b",
		"https://example.com/a\nb",
		"https://example.com/a\x00b",
		"https://example.com/a\x1bb",
	}
	for _, raw := range rejected {
		if fetchableURL.MatchString(raw) {
			t.Errorf("fetchableURL.MatchString(%q) = true, want false", raw)
		}
	}
}

func TestFetchRefusesURLsItWillNotRequest(t *testing.T) {
	tests := []struct {
		raw string
		err error
	}{
		{"https://example.com/a\nb", ErrInvalidURL},
		{"https://example.com/a b", ErrInvalidURL},
		{"https://user:pass@example.com/", ErrInvalidURL},
		{"ftp://example.com/x", ErrInvalidURL},
		{"example.com/x", ErrInvalidURL},
		// A literal address needs no name resolution, so this case stays
		// offline.
		{"https://127.0.0.1/x", ErrBlocked},
		{"https://169.254.169.254/latest/meta-data/", ErrBlocked},
	}
	for _, tt := range tests {
		_, err := Fetch(context.Background(), tt.raw)
		if err == nil {
			t.Errorf("Fetch(%q) = nil, want %v", tt.raw, tt.err)
			continue
		}
		if !errors.Is(err, tt.err) {
			t.Errorf("Fetch(%q) = %v, want %v", tt.raw, err, tt.err)
		}
	}
}
