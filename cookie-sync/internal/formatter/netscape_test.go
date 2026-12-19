package formatter

import (
	"strings"
	"testing"

	"ytvault/cookie-sync/internal/model"
)

func TestFormatHttpOnlySessionAndDeterministicOrder(t *testing.T) {
	cookies := []model.Cookie{
		{
			Domain: ".youtube.com", IncludeSubdomains: true, Path: "/", Secure: true,
			ExpiresUTC: 4102444800, Name: "SID", Value: "sid-value", HTTPOnly: true,
		},
		{
			Domain: ".youtube.com", IncludeSubdomains: true, Path: "/", Secure: true,
			ExpiresUTC: 0, Name: "PREF", Value: "pref-value",
		},
		{
			Domain: "accounts.google.com", IncludeSubdomains: false, Path: "", Secure: true,
			ExpiresUTC: 4102444800, Name: "SAPISID", Value: "sapisid-value", HTTPOnly: true,
		},
	}

	got, err := Format(cookies)
	if err != nil {
		t.Fatalf("Format() error = %v", err)
	}
	want := Header +
		".youtube.com\tTRUE\t/\tTRUE\t0\tPREF\tpref-value\n" +
		"#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t4102444800\tSID\tsid-value\n" +
		"#HttpOnly_accounts.google.com\tFALSE\t/\tTRUE\t4102444800\tSAPISID\tsapisid-value\n"
	if string(got) != want {
		t.Fatalf("Format() =\n%s\nwant:\n%s", got, want)
	}
	if !strings.HasPrefix(string(got), "# Netscape HTTP Cookie File\n") {
		t.Fatalf("missing mandatory first line")
	}
}

func TestFormatRejectsControlCharacters(t *testing.T) {
	base := model.Cookie{
		Domain: ".youtube.com", IncludeSubdomains: true, Path: "/", Secure: true,
		ExpiresUTC: 4102444800, Name: "SID", Value: "safe",
	}
	cases := map[string]func(*model.Cookie){
		"tab in value":    func(c *model.Cookie) { c.Value = "a\tb" },
		"cr in value":     func(c *model.Cookie) { c.Value = "a\rb" },
		"lf in value":     func(c *model.Cookie) { c.Value = "a\nb" },
		"nul in value":    func(c *model.Cookie) { c.Value = "a\x00b" },
		"tab in name":     func(c *model.Cookie) { c.Name = "S\tID" },
		"newline in path": func(c *model.Cookie) { c.Path = "/\n1" },
		"newline in dom":  func(c *model.Cookie) { c.Domain = ".youtube.com\n" },
		"empty name":      func(c *model.Cookie) { c.Name = "" },
		"empty domain":    func(c *model.Cookie) { c.Domain = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := base
			mutate(&c)
			if _, err := Format([]model.Cookie{c}); err == nil {
				t.Fatalf("Format() error = nil, want rejection")
			}
		})
	}
}
