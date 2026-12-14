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
		specs := []struct {
			name        string
			contentType string
		}{
			{name: "app.css", contentType: "text/css; charset=utf-8"},
			{name: "app.js", contentType: "text/javascript; charset=utf-8"},
		}
		staticAssets = make(map[string]staticAsset, len(specs))
		for _, sp := range specs {
			data, err := staticFS.ReadFile("static/" + sp.name)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(data)
			staticAssets[sp.name] = staticAsset{
				data:        data,
				contentType: sp.contentType,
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
