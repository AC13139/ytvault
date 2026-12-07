package ytdlp

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A PO token lets yt-dlp ask YouTube's player API for a video without
// hitting the bot check. Without a token the player API answers every
// request with "Sign in to confirm you're not a bot" — and yt-dlp's own
// way of getting a token needs the web client, which is blocked by the very
// same check (Issue #29).
//
// The provider is optional. Without one, yt-dlp behaves exactly as it did
// before: the deployment does not depend on it, and nothing is added to
// the arguments.

const (
	// POTokenProviderEnv names the environment variable that points at a
	// provider. Unset or empty means no provider.
	POTokenProviderEnv = "YTVAULT_POT_PROVIDER_URL"
	// POTokenPluginEnv names the environment variable that points at the
	// yt-dlp plugin archive to install.
	POTokenPluginEnv = "YTVAULT_POT_PROVIDER_PLUGIN"
	// potPluginPath is where the image keeps the plugin archive.
	potPluginPath = "/opt/yt-dlp-plugins/bgutil-ytdlp-pot-provider.zip"
	// potProbeTimeout bounds the check for a provider.
	potProbeTimeout = 3 * time.Second
	// potProbeInterval is how long a check is trusted.
	potProbeInterval = 5 * time.Minute
)

// potProvider remembers the provider and whether it is in use.
var potProvider = struct {
	mu        sync.Mutex
	url       string
	inUse     bool
	checkedAt time.Time
}{}

// EnablePOTokenProvider points yt-dlp at a PO token provider.
//
// It returns true when the provider is in use. A provider that is not
// configured, does not answer, or whose plugin cannot be installed leaves
// yt-dlp exactly as it was.
func EnablePOTokenProvider(baseURL string) bool {
	potProvider.mu.Lock()
	potProvider.url = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	potProvider.inUse = false
	potProvider.checkedAt = time.Time{}
	potProvider.mu.Unlock()
	if potProvider.url == "" {
		return false
	}
	return RefreshPOTokenProvider()
}

// RefreshPOTokenProvider checks whether the configured provider answers and,
// when it does, installs its plugin and points yt-dlp at it.
//
// The check is remembered for a few minutes, so a download does not wait
// for it every time.
func RefreshPOTokenProvider() bool {
	potProvider.mu.Lock()
	url := potProvider.url
	checkedAt := potProvider.checkedAt
	inUse := potProvider.inUse
	potProvider.mu.Unlock()

	if url == "" {
		return false
	}
	if !checkedAt.IsZero() && time.Since(checkedAt) < potProbeInterval {
		return inUse
	}

	ok := probePOTokenProvider(url)
	if ok {
		ok = installPOTokenPlugin()
	}

	potProvider.mu.Lock()
	potProvider.checkedAt = time.Now()
	potProvider.inUse = ok
	potProvider.mu.Unlock()

	if !ok {
		log.Printf("ytdlp: no PO token provider at %s; yt-dlp keeps asking YouTube without a token", url)
	}
	return ok
}

// potProviderArgs returns the yt-dlp arguments for the provider, when one is
// in use.
func potProviderArgs() []string {
	potProvider.mu.Lock()
	defer potProvider.mu.Unlock()
	if !potProvider.inUse || potProvider.url == "" {
		return nil
	}
	return []string{"--extractor-args", "youtubepot-bgutilhttp:base_url=" + potProvider.url}
}

// probePOTokenProvider asks the provider whether it is there. The provider
// answers "pong" on /ping.
func probePOTokenProvider(baseURL string) bool {
	client := &http.Client{Timeout: potProbeTimeout}
	resp, err := client.Get(baseURL + "/ping")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// installPOTokenPlugin puts the provider's yt-dlp plugin where yt-dlp
// looks for plugins. Without it yt-dlp does not know the
// "youtubepot-bgutilhttp" argument and the provider is never asked.
func installPOTokenPlugin() bool {
	src := os.Getenv(POTokenPluginEnv)
	if src == "" {
		src = potPluginPath
	}
	data, err := os.ReadFile(src)
	if err != nil {
		log.Printf("ytdlp: no PO token plugin at %s: %v", src, err)
		return false
	}
	dir, err := userPluginDir()
	if err != nil {
		log.Printf("ytdlp: cannot find the plugin directory: %v", err)
		return false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("ytdlp: cannot create the plugin directory %s: %v", dir, err)
		return false
	}
	dst := filepath.Join(dir, "bgutil-ytdlp-pot-provider.zip")
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		log.Printf("ytdlp: cannot install the PO token plugin: %v", err)
		return false
	}
	log.Printf("ytdlp: PO token plugin installed in %s", dir)
	return true
}

// userPluginDir is where yt-dlp looks for the plugins of the user it runs
// as.
func userPluginDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "yt-dlp", "plugins"), nil
}

// POTokenProviderURL returns the provider yt-dlp is using, or an empty
// string when there is none.
func POTokenProviderURL() string {
	potProvider.mu.Lock()
	defer potProvider.mu.Unlock()
	if !potProvider.inUse {
		return ""
	}
	return potProvider.url
}
