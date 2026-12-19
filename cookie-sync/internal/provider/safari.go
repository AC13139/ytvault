package provider

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"strings"

	"ytvault/cookie-sync/internal/model"
)

const (
	safariMacEpochOffset = 978307200 // seconds between 1970-01-01 and 2001-01-01 UTC
	safariCookieHeader   = 56
)

// Safari reads macOS Safari's Cookies.binarycookies file directly. It needs
// Full Disk Access when run on macOS.
type Safari struct {
	Path string
}

// Fetch implements Provider by parsing the Safari binary cookie store.
func (s Safari) Fetch(_ context.Context) (Result, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return Result{}, fmt.Errorf("read Safari cookies: %w", err)
	}
	cookies, err := ParseBinaryCookies(data)
	if err != nil {
		return Result{}, fmt.Errorf("parse Safari cookies: %w", err)
	}
	return Result{Source: "safari", Cookies: cookies}, nil
}

// ParseBinaryCookies parses the Safari Cookies.binarycookies container.
func ParseBinaryCookies(data []byte) ([]model.Cookie, error) {
	if len(data) < 8 || !bytes.Equal(data[:4], []byte("cook")) {
		return nil, fmt.Errorf("invalid binarycookies magic")
	}
	numPages := int(binary.BigEndian.Uint32(data[4:8]))
	tableEnd := 8 + 4*numPages
	if numPages < 0 || numPages > 4096 || tableEnd > len(data) {
		return nil, fmt.Errorf("invalid page count %d", numPages)
	}
	offset := tableEnd
	var cookies []model.Cookie
	for p := 0; p < numPages; p++ {
		pageSize := int(binary.BigEndian.Uint32(data[8+p*4 : 12+p*4]))
		if pageSize <= 0 || pageSize > len(data)-offset {
			return nil, fmt.Errorf("page %d out of bounds", p)
		}
		pageCookies, err := parseSafariPage(data[offset : offset+pageSize])
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", p, err)
		}
		cookies = append(cookies, pageCookies...)
		offset += pageSize
	}
	return cookies, nil
}

func parseSafariPage(page []byte) ([]model.Cookie, error) {
	if len(page) < 12 {
		return nil, fmt.Errorf("page too short")
	}
	if !bytes.Equal(page[:4], []byte{0x00, 0x00, 0x01, 0x00}) {
		return nil, fmt.Errorf("unexpected page header")
	}
	count := int(binary.LittleEndian.Uint32(page[4:8]))
	if count < 0 || count > (len(page)-12)/4 {
		return nil, fmt.Errorf("invalid cookie count %d", count)
	}
	cookies := make([]model.Cookie, 0, count)
	for i := 0; i < count; i++ {
		off := int(binary.LittleEndian.Uint32(page[8+i*4 : 12+i*4]))
		if off < 0 || off+safariCookieHeader > len(page) {
			return nil, fmt.Errorf("cookie %d out of bounds", i)
		}
		rec := page[off:]
		if size := int(binary.LittleEndian.Uint32(rec[:4])); size >= safariCookieHeader && size <= len(rec) {
			rec = rec[:size]
		}
		flags := binary.LittleEndian.Uint32(rec[8:12])
		domain, err := readSafariString(rec, int(binary.LittleEndian.Uint32(rec[16:20])))
		if err != nil {
			return nil, fmt.Errorf("cookie %d domain: %w", i, err)
		}
		name, err := readSafariString(rec, int(binary.LittleEndian.Uint32(rec[20:24])))
		if err != nil {
			return nil, fmt.Errorf("cookie %d name: %w", i, err)
		}
		path, err := readSafariString(rec, int(binary.LittleEndian.Uint32(rec[24:28])))
		if err != nil {
			return nil, fmt.Errorf("cookie %d path: %w", i, err)
		}
		value, err := readSafariString(rec, int(binary.LittleEndian.Uint32(rec[28:32])))
		if err != nil {
			return nil, fmt.Errorf("cookie %d value: %w", i, err)
		}
		expiryRaw := math.Float64frombits(binary.LittleEndian.Uint64(rec[40:48]))
		expires := int64(0)
		if expiryRaw > 0 && !math.IsNaN(expiryRaw) && !math.IsInf(expiryRaw, 0) {
			unix := expiryRaw + safariMacEpochOffset
			if unix > 0 && unix < float64(math.MaxInt64) {
				expires = int64(unix)
			}
		}
		cookies = append(cookies, model.Cookie{
			Domain:            domain,
			IncludeSubdomains: strings.HasPrefix(domain, "."),
			Path:              path,
			Secure:            flags&0x1 != 0,
			ExpiresUTC:        expires,
			Name:              name,
			Value:             value,
			HTTPOnly:          flags&0x4 != 0,
		})
	}
	return cookies, nil
}

func readSafariString(rec []byte, off int) (string, error) {
	if off < 0 || off >= len(rec) {
		return "", fmt.Errorf("string offset %d out of bounds", off)
	}
	end := bytes.IndexByte(rec[off:], 0)
	if end < 0 {
		return "", fmt.Errorf("unterminated string at %d", off)
	}
	return string(rec[off : off+end]), nil
}
