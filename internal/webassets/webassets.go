package webassets

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

//go:embed all:dist
var embedded embed.FS

// Handler serves pre-compressed (.br / .gz) embedded static assets and falls back
// to p.html for public routes or index.html for the main SPA workspace.
type Handler struct {
	fsys   fs.FS
	etagMu sync.RWMutex
	etags  map[string]string
	cspApp string
	cspPub string
}

func New() *Handler {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic(err)
	}
	return &Handler{
		fsys:  sub,
		etags: make(map[string]string),
		cspApp: "default-src 'self'; script-src 'self' blob:; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; " +
			"img-src 'self' data: blob: https: http:; media-src 'self' blob: https: http:; font-src 'self' data:; " +
			"connect-src 'self' https: http:; frame-src 'self' blob: data:; object-src 'none'; base-uri 'self'; frame-ancestors 'self'",
		cspPub: "default-src 'self'; script-src 'self' blob:; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; " +
			"img-src 'self' data: blob: https: http:; media-src 'self' blob: https: http:; font-src 'self' data:; " +
			"connect-src 'self' https: http:; frame-src 'self' blob: data:; object-src 'none'; base-uri 'self'; frame-ancestors 'self'",
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	reqPath := path.Clean("/" + r.URL.Path)
	rel := strings.TrimPrefix(reqPath, "/")

	// Direct static asset lookup.
	if rel != "" && rel != "index.html" && rel != "p.html" {
		if h.tryServeFile(w, r, rel, strings.HasPrefix(rel, "assets/")) {
			return
		}
		if strings.HasPrefix(rel, "assets/") {
			http.NotFound(w, r)
			return
		}
	}

	// SPA route selection: public entry vs main app entry.
	entry := "index.html"
	csp := h.cspApp
	if isPublicRoute(reqPath) {
		entry = "p.html"
		csp = h.cspPub
	}
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("Cache-Control", "no-cache")
	if !h.tryServeFile(w, r, entry, false) {
		if entry != "index.html" && h.tryServeFile(w, r, "index.html", false) {
			return
		}
		http.NotFound(w, r)
	}
}

func isPublicRoute(p string) bool {
	if p == "/c" || strings.HasPrefix(p, "/c/") {
		return true
	}
	if p == "/send" || strings.HasPrefix(p, "/send/") {
		return true
	}
	if p == "/drop" || strings.HasPrefix(p, "/drop/") {
		return true
	}
	if strings.HasPrefix(p, "/s/") || strings.HasPrefix(p, "/d/") || strings.HasPrefix(p, "/m/") {
		return true
	}
	return false
}

func (h *Handler) existsFile(rel string) bool {
	info, err := fs.Stat(h.fsys, rel)
	return err == nil && !info.IsDir()
}

func (h *Handler) tryServeFile(w http.ResponseWriter, r *http.Request, rel string, immutable bool) bool {
	if strings.Contains(rel, "..") {
		return false
	}
	hasRaw := h.existsFile(rel)
	hasBr := h.existsFile(rel + ".br")
	hasGz := h.existsFile(rel + ".gz")
	if !hasRaw && !hasBr && !hasGz {
		return false
	}

	ae := r.Header.Get("Accept-Encoding")
	servePath := rel
	encoding := ""
	gunzipFallback := false

	if hasBr && strings.Contains(ae, "br") {
		servePath = rel + ".br"
		encoding = "br"
	} else if hasGz && strings.Contains(ae, "gzip") {
		servePath = rel + ".gz"
		encoding = "gzip"
	} else if hasRaw {
		servePath = rel
	} else if hasGz {
		// Rare client sending no Accept-Encoding: transparently gunzip embedded .gz copy
		servePath = rel + ".gz"
		gunzipFallback = true
	} else {
		return false
	}

	data, err := fs.ReadFile(h.fsys, servePath)
	if err != nil {
		return false
	}
	if gunzipFallback {
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return false
		}
		data, err = io.ReadAll(gr)
		_ = gr.Close()
		if err != nil {
			return false
		}
	}

	etagKey := servePath
	if gunzipFallback {
		etagKey = rel + ":plain"
	}
	etag := h.getETag(etagKey, data)
	w.Header().Add("Vary", "Accept-Encoding")
	w.Header().Set("ETag", etag)

	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-cache")
	}

	if ct := contentTypeFor(rel); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
	}

	if match := r.Header.Get("If-None-Match"); match != "" && match == etag {
		w.WriteHeader(http.StatusNotModified)
		return true
	}

	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
	return true
}

func (h *Handler) getETag(key string, data []byte) string {
	h.etagMu.RLock()
	if et, ok := h.etags[key]; ok {
		h.etagMu.RUnlock()
		return et
	}
	h.etagMu.RUnlock()

	sum := sha256.Sum256(data)
	et := `"` + hex.EncodeToString(sum[:8]) + `"`
	h.etagMu.Lock()
	h.etags[key] = et
	h.etagMu.Unlock()
	return et
}

func contentTypeFor(rel string) string {
	ext := strings.ToLower(filepath.Ext(rel))
	switch ext {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".woff2":
		return "font/woff2"
	case ".json", ".webmanifest":
		return "application/json; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	default:
		return mime.TypeByExtension(ext)
	}
}
