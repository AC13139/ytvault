package ytdlp

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// potProviderServer is a provider that answers the ping the app probes.
func potProviderServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ping" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("pong"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// resetPOTokenProvider puts the provider state back to what it is without a
// provider.
func resetPOTokenProvider(t *testing.T) {
	t.Helper()
	clearPOTokenProvider()
	t.Cleanup(clearPOTokenProvider)
}

// clearPOTokenProvider forgets the provider.
func clearPOTokenProvider() {
	potProvider.mu.Lock()
	potProvider.url = ""
	potProvider.inUse = false
	potProvider.checkedAt = time.Time{}
	potProvider.mu.Unlock()
}

// fakePlugin writes a plugin archive where the app would look for it.
func fakePlugin(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bgutil-ytdlp-pot-provider.zip")
	if err := os.WriteFile(path, []byte("PK\x03\x04not-really-a-zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestPOTokenProviderIsUsedWhenItAnswers: a provider that answers is
// pointed at, and the plugin is installed for yt-dlp to find.
func TestPOTokenProviderIsUsedWhenItAnswers(t *testing.T) {
	resetPOTokenProvider(t)
	srv := potProviderServer(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(POTokenPluginEnv, fakePlugin(t))

	if !EnablePOTokenProvider(srv.URL) {
		t.Fatal("the provider should be in use")
	}
	joined := strings.Join(baseArgs(), " ")
	if !strings.Contains(joined, "youtubepot-bgutilhttp:base_url="+srv.URL) {
		t.Fatalf("the provider is not in the arguments: %s", joined)
	}
	plugin := filepath.Join(home, ".config", "yt-dlp", "plugins", "bgutil-ytdlp-pot-provider.zip")
	if _, err := os.Stat(plugin); err != nil {
		t.Fatalf("the plugin was not installed: %v", err)
	}
	if got := POTokenProviderURL(); got != srv.URL {
		t.Fatalf("provider URL = %q", got)
	}
}

// TestPOTokenProviderIsIgnoredWhenItDoesNotAnswer: a provider that cannot
// be reached leaves yt-dlp exactly as it was.
func TestPOTokenProviderIsIgnoredWhenItDoesNotAnswer(t *testing.T) {
	resetPOTokenProvider(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(POTokenPluginEnv, fakePlugin(t))

	// A server that answers nothing but the ping with an error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	if EnablePOTokenProvider(srv.URL) {
		t.Fatal("a provider that does not answer must not be used")
	}
	joined := strings.Join(baseArgs(), " ")
	if strings.Contains(joined, "youtubepot-bgutilhttp") {
		t.Fatalf("the provider is in the arguments anyway: %s", joined)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "yt-dlp", "plugins")); !os.IsNotExist(err) {
		t.Fatal("the plugin was installed for a provider that does not answer")
	}
}

// TestPOTokenProviderIsOptional: without one, nothing changes.
func TestPOTokenProviderIsOptional(t *testing.T) {
	resetPOTokenProvider(t)
	t.Setenv("HOME", t.TempDir())

	if EnablePOTokenProvider("") {
		t.Fatal("there is no provider")
	}
	joined := strings.Join(baseArgs(), " ")
	if strings.Contains(joined, "youtubepot-bgutilhttp") {
		t.Fatalf("the provider is in the arguments: %s", joined)
	}
	if got := POTokenProviderURL(); got != "" {
		t.Fatalf("provider URL = %q", got)
	}
}

// TestPOTokenProviderWithoutThePlugin: a provider that answers but whose
// plugin is missing is not used — yt-dlp would not know the argument.
func TestPOTokenProviderWithoutThePlugin(t *testing.T) {
	resetPOTokenProvider(t)
	srv := potProviderServer(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(POTokenPluginEnv, filepath.Join(t.TempDir(), "missing.zip"))

	if EnablePOTokenProvider(srv.URL) {
		t.Fatal("a provider without its plugin must not be used")
	}
	if strings.Contains(strings.Join(baseArgs(), " "), "youtubepot-bgutilhttp") {
		t.Fatal("the provider is in the arguments anyway")
	}
}
