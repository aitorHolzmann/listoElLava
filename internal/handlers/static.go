package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/aitorHolzmann/listoElLava/internal/views"
)

func serveStatic(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if file == "" || strings.ContainsAny(file, `/\`) || file == "." || file == ".." || strings.Contains(file, "..") {
		http.NotFound(w, r)
		return
	}

	assetPath := "static/" + file
	if !fs.ValidPath(assetPath) {
		http.NotFound(w, r)
		return
	}

	data, err := fs.ReadFile(views.StaticFS, assetPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`

	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", staticContentType(file))

	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func staticContentType(file string) string {
	ext := strings.ToLower(path.Ext(file))
	switch ext {
	case ".js":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	default:
		if ct := mime.TypeByExtension(ext); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}

func etagMatches(headerVal, etag string) bool {
	if headerVal == "" {
		return false
	}
	for _, part := range strings.Split(headerVal, ",") {
		tag := strings.TrimSpace(part)
		if tag == "*" || tag == etag || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}
