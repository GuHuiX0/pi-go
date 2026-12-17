package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"strings"
	"sync"
)

//go:embed static/*
var staticFS embed.FS

type staticAsset struct {
	data        []byte
	contentType string
	etag        string
}

var (
	staticAssetsOnce sync.Once
	staticAssets     map[string]staticAsset
)

func loadStaticAssets() map[string]staticAsset {
	staticAssetsOnce.Do(func() {
		entries, err := staticFS.ReadDir("static")
		if err != nil {
			staticAssets = map[string]staticAsset{}
			return
		}
		staticAssets = make(map[string]staticAsset, len(entries))
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			name := de.Name()
			var contentType string
			switch {
			case strings.HasSuffix(name, ".css"):
				contentType = "text/css; charset=utf-8"
			case name == "pi.svg":
				contentType = "image/svg+xml"
			case strings.HasSuffix(name, ".woff2"):
				contentType = "font/woff2"
			case strings.HasSuffix(name, ".js"):
				contentType = "text/javascript; charset=utf-8"
			default:
				continue
			}
			data, rerr := staticFS.ReadFile("static/" + name)
			if rerr != nil {
				continue
			}
			sum := sha256.Sum256(data)
			staticAssets[name] = staticAsset{
				data:        data,
				contentType: contentType,
				etag:        `"` + hex.EncodeToString(sum[:16]) + `"`,
			}
		}
	})
	return staticAssets
}

func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" {
			return true
		}
		cand = strings.TrimPrefix(cand, "W/")
		if cand == etag {
			return true
		}
	}
	return false
}
