package webassets

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebAssetsServing(t *testing.T) {
	h := New()

	// App SPA route
	req := httptest.NewRequest(http.MethodGet, "/files/home", nil)
	req.Header.Set("Accept-Encoding", "br, gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("unexpected content-type: %s", ct)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("missing strict CSP: %s", csp)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}

	// Conditional 304
	req2 := httptest.NewRequest(http.MethodGet, "/files/home", nil)
	req2.Header.Set("Accept-Encoding", "br, gzip")
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", rec2.Code)
	}

	// Public route selects p.html
	req3 := httptest.NewRequest(http.MethodGet, "/c", nil)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), "public") && !strings.Contains(rec3.Body.String(), "Cubby") {
		t.Fatalf("unexpected public page response: %d", rec3.Code)
	}

	// Missing asset returns 404
	req4 := httptest.NewRequest(http.MethodGet, "/assets/does-not-exist.js", nil)
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing asset, got %d", rec4.Code)
	}
}
