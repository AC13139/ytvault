// Package netguard provides HTTP clients that refuse to reach internal
// network addresses.
//
// It exists because YtVault fetches user-supplied URLs (poster images,
// image searches). Without a guard, a request can be pointed at a cloud
// metadata endpoint (169.254.169.254) or at a service listening on the
// host's private network, and the response body is written to disk and
// served back.
//
// The guard works in two layers:
//
//  1. Validation resolves the hostname and rejects any address in a
//     private, loopback, link-local, or otherwise reserved range.
//  2. The dialer resolves the hostname itself and connects to the IP it
//     just checked, so a DNS answer that changes between validation and
//     connection (rebinding) cannot slip through.
//
// Every redirect hop is re-validated, because a redirect can move the
// request to a different host.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// ErrBlocked is returned when a URL resolves to an address the server must
// not reach.
var ErrBlocked = errors.New("url resolves to a private or internal address")

// ErrInvalidURL is returned when a URL is not one the server is willing to
// fetch: it is not a well-formed http(s) URL.
var ErrInvalidURL = errors.New("invalid url")

// fetchTimeout is the time a single fetch may take, fetchRedirects is the
// number of redirects it may follow.
const (
	fetchTimeout   = 10 * time.Second
	fetchRedirects = 3
)

// fetchableURL matches an absolute http(s) URL that carries no whitespace and
// no control character, and whose host is free of the delimiters that would
// let a second URL hide inside it.
//
// It is a syntax check, not a network check. It rejects the shapes that make
// URL parsers disagree with each other - a space inside the URL, a userinfo
// section - so that the address check in ValidateURL is applied to exactly
// the URL that is later fetched. Whether the host may be reached at all is
// decided by ValidateURL and by the dialer in Client.
var fetchableURL = regexp.MustCompile(
	`(?i)^https?://` + urlHostPattern + `(?:/` + urlRestPattern + `)?(?:\?` + urlRestPattern + `)?(?:#` + urlRestPattern + `)?$`)

const (
	// urlHostPattern matches the host of an absolute URL: everything up to
	// the first character that would start the path, the query, the
	// fragment or a userinfo section.
	urlHostPattern = `[^\s\x00-\x1f\x7f/?#@]+`
	// urlRestPattern matches a path, a query or a fragment: anything but
	// whitespace and control characters.
	urlRestPattern = `[^\s\x00-\x1f\x7f]*`
)

// reservedCIDRs covers ranges that net.IP's Is* helpers do not classify.
var reservedCIDRs = func() []*net.IPNet {
	cidrs := []string{
		"100.64.0.0/10",   // carrier-grade NAT
		"192.0.0.0/24",    // IETF protocol assignments
		"198.18.0.0/15",   // benchmarking
		"192.0.2.0/24",    // TEST-NET-1
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"240.0.0.0/4",     // reserved
		"2001:db8::/32",   // documentation
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

// The IPv6 ranges that carry an IPv4 address inside them. A NAT64, 6to4 or
// Teredo address is a tunnel: the host reaches the IPv4 address it embeds,
// so that address, not the IPv6 one, decides where the request ends up.
var (
	// nat64Prefix is the well-known prefix of RFC 6052. It embeds the IPv4
	// address in the last four bytes.
	nat64Prefix = mustCIDR("64:ff9b::/96")
	// nat64LocalPrefix is the local-use prefix of RFC 8215. It embeds the
	// IPv4 address in bytes six to nine.
	nat64LocalPrefix = mustCIDR("64:ff9b:1::/48")
	// sixToFourPrefix is the 6to4 range of RFC 3056. It embeds the IPv4
	// address in bytes two to five.
	sixToFourPrefix = mustCIDR("2002::/16")
	// teredoPrefix is the Teredo range of RFC 4380. It keeps the IPv4
	// address in the last four bytes, inverted.
	teredoPrefix = mustCIDR("2001::/32")
)

// mustCIDR parses a CIDR and panics on a malformed one. The prefixes are
// constants, so a failure here is a mistake in this file.
func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// embeddedIPv4 returns the IPv4 address that ip carries inside it, or nil if
// ip is not a tunnel address.
func embeddedIPv4(ip net.IP) net.IP {
	v6 := ip.To16()
	if v6 == nil {
		return nil
	}
	switch {
	case nat64Prefix.Contains(v6):
		return net.IP(append([]byte(nil), v6[12:16]...))
	case nat64LocalPrefix.Contains(v6):
		return net.IP(append([]byte(nil), v6[6:10]...))
	case sixToFourPrefix.Contains(v6):
		return net.IP(append([]byte(nil), v6[2:6]...))
	case teredoPrefix.Contains(v6):
		// Teredo keeps the IPv4 address in the last four bytes with every
		// bit inverted.
		v4 := make(net.IP, 4)
		for i := range v4 {
			v4[i] = v6[12+i] ^ 0xff
		}
		return v4
	}
	return nil
}

// IsPublicIP reports whether ip is an address the server may connect to.
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsInterfaceLocalMulticast() {
		return false
	}
	// A tunnel address reaches the IPv4 address it embeds, so an embedded
	// address inside the network is as good as a direct one.
	if v4 := embeddedIPv4(ip); v4 != nil && !IsPublicIP(v4) {
		return false
	}
	for _, n := range reservedCIDRs {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}

// ValidateURL parses raw and rejects it unless it is an http(s) URL whose
// host resolves only to public addresses.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: url must be http or https", ErrInvalidURL)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: url has no host", ErrInvalidURL)
	}
	ips, err := resolve(host)
	if err != nil {
		return err
	}
	for _, ip := range ips {
		if !IsPublicIP(ip) {
			return ErrBlocked
		}
	}
	return nil
}

// resolve returns the addresses host points at. A literal IP is returned
// as-is so that ValidateURL also works for address literals.
func resolve(host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, fmt.Errorf("resolve host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("host %q did not resolve", host)
	}
	return ips, nil
}

// Client returns an http.Client that only connects to public addresses.
//
// Redirects are followed (up to maxRedirects) but each hop is re-validated.
// The proxy is deliberately not used: with a proxy in the path the client
// would connect to the proxy rather than to the validated address, which
// would defeat the check.
func Client(timeout time.Duration, maxRedirects int) *http.Client {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}

	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("split address %q: %w", addr, err)
			}
			ips, err := resolve(host)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				if !IsPublicIP(ip) {
					lastErr = ErrBlocked
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = ErrBlocked
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("too many redirects")
			}
			return ValidateURL(req.URL.String())
		},
	}
}

// guardedClient is the client Fetch uses. It is shared so that connections
// are reused between fetches.
var guardedClient = Client(fetchTimeout, fetchRedirects)

// Fetch retrieves rawURL over HTTP.
//
// The URL is checked before it is fetched and the check cannot be left out:
// a caller that validates a URL and then fetches it with a client of its own
// can forget the validation. Fetch refuses a URL that is not a well-formed
// http(s) URL and a host that does not resolve to public addresses, and it
// fetches through Client, which re-checks every address at connect time and
// re-validates every redirect hop.
//
// The caller must close the response body and bound how much of it it reads.
func Fetch(ctx context.Context, rawURL string) (*http.Response, error) {
	if !fetchableURL.MatchString(rawURL) {
		return nil, fmt.Errorf("%w: it must be an absolute http(s) url without whitespace, control characters or credentials", ErrInvalidURL)
	}
	if err := ValidateURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	return guardedClient.Do(req)
}
