// Package config loads and validates the local config.json. The output path
// is trusted only from this file, never from the extension message.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Config is the on-disk cookie-sync-host configuration.
type Config struct {
	OutputPath           string   `json:"output_path"`
	AllowedDomains       []string `json:"allowed_domains"`
	RequiredAuthCookies  []string `json:"required_auth_cookies"`
	WebhookURL           string   `json:"webhook_url"`
	WebhookOnFailureOnly bool     `json:"webhook_on_failure_only"`
	SMBCompatMode        bool     `json:"smb_compat_mode"`
}

// Load reads and validates path. Warnings are non-fatal issues (for example
// overly permissive file mode) that the caller should log.
func Load(path string) (*Config, []string, error) {
	var warnings []string
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, fmt.Errorf("stat config: %w", err)
	}
	if runtime.GOOS != "windows" {
		if mode := info.Mode().Perm(); mode&0o077 != 0 {
			warnings = append(warnings, fmt.Sprintf("config %s permissions are too open (%04o); recommend 0600", path, mode))
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, warnings, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, warnings, fmt.Errorf("parse config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, warnings, fmt.Errorf("parse config: unexpected trailing data")
	}
	if err := cfg.Validate(); err != nil {
		return nil, warnings, err
	}
	// Resolve a relative output_path against the config file's directory, not
	// the browser-chosen working directory the host inherits.
	if !filepath.IsAbs(cfg.OutputPath) {
		cfg.OutputPath = filepath.Clean(filepath.Join(filepath.Dir(path), cfg.OutputPath))
	}
	return &cfg, warnings, nil
}

// Validate normalizes and checks the configuration.
func (c *Config) Validate() error {
	c.OutputPath = strings.TrimSpace(c.OutputPath)
	if c.OutputPath == "" {
		return fmt.Errorf("output_path is required")
	}
	if len(c.AllowedDomains) == 0 {
		return fmt.Errorf("allowed_domains must not be empty")
	}
	domains := make([]string, 0, len(c.AllowedDomains))
	for _, d := range c.AllowedDomains {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" {
			continue
		}
		if strings.ContainsAny(d, "\t\r\n\x00") {
			return fmt.Errorf("allowed_domains contains invalid characters")
		}
		domains = append(domains, d)
	}
	if len(domains) == 0 {
		return fmt.Errorf("allowed_domains must contain a domain")
	}
	c.AllowedDomains = domains

	if len(c.RequiredAuthCookies) == 0 {
		return fmt.Errorf("required_auth_cookies must not be empty")
	}
	names := make([]string, 0, len(c.RequiredAuthCookies))
	for _, n := range c.RequiredAuthCookies {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if strings.ContainsAny(n, "\t\r\n\x00") {
			return fmt.Errorf("required_auth_cookies contains invalid characters")
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return fmt.Errorf("required_auth_cookies must contain a cookie name")
	}
	c.RequiredAuthCookies = names

	c.WebhookURL = strings.TrimSpace(c.WebhookURL)
	if c.WebhookURL != "" {
		u, err := url.Parse(c.WebhookURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("webhook_url must be an http or https URL")
		}
	}
	return nil
}
