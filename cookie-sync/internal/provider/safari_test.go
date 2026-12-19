package provider

import (
	"os"
	"testing"
	"ytvault/cookie-sync/internal/model"
)

func TestParseSafariSyntheticFixture(t *testing.T) {
	data, err := os.ReadFile("../../testdata/synthetic.binarycookies")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	cookies, err := ParseBinaryCookies(data)
	if err != nil {
		t.Fatalf("ParseBinaryCookies() error = %v", err)
	}
	if len(cookies) != 2 {
		t.Fatalf("got %d cookies, want 2", len(cookies))
	}
	want := model.Cookie{
		Domain: ".youtube.com", IncludeSubdomains: true, Path: "/", Secure: true,
		ExpiresUTC: 4102444800, Name: "SID", Value: "fixture-safari-sid", HTTPOnly: true,
	}
	if cookies[0] != want {
		t.Fatalf("first cookie = %+v, want %+v", cookies[0], want)
	}
	if cookies[1].Name != "PREF" || cookies[1].ExpiresUTC != 0 || cookies[1].HTTPOnly {
		t.Fatalf("unexpected session cookie: %+v", cookies[1])
	}
}

func TestParseSafariRejectsMalformedInput(t *testing.T) {
	cases := map[string][]byte{
		"empty":         nil,
		"bad magic":     []byte("nope"),
		"truncated":     []byte("cook\x00\x00\x00\x01"),
		"bad page size": append([]byte("cook\x00\x00\x00\x01\x00\x00\x00\x02"), 0, 0),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseBinaryCookies(data); err == nil {
				t.Fatalf("ParseBinaryCookies() error = nil, want error")
			}
		})
	}
}
