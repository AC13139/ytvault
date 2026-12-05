package mediaserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"ytvault/internal/netguard"
)

// MaxImageBytes bounds thumbnail and poster downloads.
const MaxImageBytes = 2 << 20 // 2 MB

// thumbnailURLs are tried in order: best resolution first, with the guaranteed
// mqdefault fallback last. YouTube serves a placeholder image for missing
// resolutions, so any 200/image response is acceptable.
var thumbnailURLs = []string{
	"https://i.ytimg.com/vi/%s/maxresdefault.jpg",
	"https://i.ytimg.com/vi/%s/hqdefault.jpg",
	"https://i.ytimg.com/vi/%s/mqdefault.jpg",
}

// FetchVideoThumbnail downloads a thumbnail for videoID to dest, trying the
// resolution ladder. All outbound requests go through netguard (SSRF guard).
// A missing thumbnail is never fatal for the caller's main workflow.
func FetchVideoThumbnail(ctx context.Context, videoID, dest string) error {
	var lastErr error
	for _, tpl := range thumbnailURLs {
		url := fmt.Sprintf(tpl, videoID)
		if err := netguard.ValidateURL(url); err != nil {
			lastErr = err
			continue
		}
		if err := fetchImage(ctx, url, dest); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return fmt.Errorf("thumbnail fetch failed for %s: %w", videoID, lastErr)
}

func fetchImage(ctx context.Context, url, dest string) error {
	client := netguard.Client(15*time.Second, 3)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if len(ct) > 0 && !isImageContentType(ct) {
		return fmt.Errorf("not an image: %s", ct)
	}

	limited := io.LimitReader(resp.Body, MaxImageBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("empty image")
	}
	if len(data) > MaxImageBytes {
		return fmt.Errorf("image exceeds %d bytes", MaxImageBytes)
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func isImageContentType(ct string) bool {
	switch {
	case len(ct) >= 6 && ct[:6] == "image/":
		return true
	case ct == "application/octet-stream":
		// i.ytimg.com sometimes serves thumbnails without a specific type.
		return true
	}
	return false
}

// CopyFile copies src to dest (tmp + rename). Used to place an already
// downloaded source poster into the series directory.
func CopyFile(src, dest string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if len(data) > MaxImageBytes {
		return fmt.Errorf("file exceeds %d bytes", MaxImageBytes)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
