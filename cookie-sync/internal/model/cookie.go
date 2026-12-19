// Package model holds the browser-neutral cookie representation shared by
// the providers, validator, formatter and sink.
package model

// Cookie is the unified intermediate representation of a browser cookie.
// ExpiresUTC is Unix seconds; 0 marks a session cookie.
type Cookie struct {
	Domain            string `json:"domain"`
	IncludeSubdomains bool   `json:"include_subdomains"`
	Path              string `json:"path"`
	Secure            bool   `json:"secure"`
	ExpiresUTC        int64  `json:"expires_utc"`
	Name              string `json:"name"`
	Value             string `json:"value"`
	HTTPOnly          bool   `json:"http_only"`
}
