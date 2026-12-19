// Package notify sends sanitized status notifications to an optional
// webhook. Payloads never contain cookie values or profile data.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ytvault/internal/netguard"
)

// Payload is the sanitized webhook body.
type Payload struct {
	Status             string   `json:"status"`
	CookieCount        int      `json:"cookie_count"`
	AuthCookiesMatched []string `json:"auth_cookies_matched"`
	ErrorCode          string   `json:"error_code"`
}

// Send POSTs payload as JSON to endpoint and requires a 2xx response.
func Send(ctx context.Context, endpoint string, payload Payload) error {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return nil
	}
	if payload.AuthCookiesMatched == nil {
		payload.AuthCookiesMatched = []string{}
	}
	if err := netguard.ValidateURL(endpoint); err != nil {
		if errors.Is(err, netguard.ErrBlocked) {
			return fmt.Errorf("webhook endpoint resolves to a private or internal address")
		}
		return fmt.Errorf("webhook endpoint is not a valid public http(s) URL")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build webhook request: invalid endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	// Use the same guarded dialer policy as YtVault: public addresses only,
	// every redirect hop re-validated, no proxy.
	client := netguard.Client(5*time.Second, 3)
	resp, err := client.Do(req)
	if err != nil {
		// Do not include the endpoint URL in logs: webhook paths often carry
		// bearer secrets (e.g. Slack/Discord tokens).
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return fmt.Errorf("webhook request failed: %v", urlErr.Err)
		}
		return fmt.Errorf("webhook request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}
