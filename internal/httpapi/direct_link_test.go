package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fipot/cubby/internal/auth"
)

func TestDirectFileRawLinks(t *testing.T) {
	srv, db, authSvc, _, mountDir, cleanup := newTestStack(t)
	defer cleanup()

	// Seed a script, a markdown file, a fake mp4, and a zip archive
	_ = os.WriteFile(filepath.Join(mountDir, "deploy.sh"), []byte("#!/usr/bin/env bash\necho hello cubby\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "guide.md"), []byte("# Guide\n```yaml\na: 1\n```\n"), 0o644)
	mp4Bytes := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, bytes.Repeat([]byte("V"), 64)...)
	_ = os.WriteFile(filepath.Join(mountDir, "clip.mp4"), mp4Bytes, 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "bundle.zip"), []byte("PK\x03\x04fakezip"), 0o644)

	ctx := context.Background()
	admin, _ := db.GetUserByUsername(ctx, "admin")
	adminTok, _, _ := authSvc.CreateSession(ctx, admin, "127.0.0.1", "test")

	ensureDirect := func(relPath string) (shareID, token, rawURL string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/shares/direct", strings.NewReader(`{"mount_id":"home","path":"`+relPath+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cubby", "1")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("ensureDirect(%s): expected 200, got %d: %s", relPath, rec.Code, rec.Body.String())
		}
		var out struct {
			Share struct {
				ID string `json:"id"`
			} `json:"share"`
			Token  string `json:"token"`
			RawURL string `json:"raw_url"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Share.ID, out.Token, out.RawURL
	}

	// 1. Idempotency: calling /api/shares/direct twice for deploy.sh returns the SAME share ID
	id1, tok1, raw1 := ensureDirect("deploy.sh")
	id2, tok2, raw2 := ensureDirect("deploy.sh")
	if id1 != id2 || tok1 != tok2 || raw1 != raw2 {
		t.Fatalf("expected idempotent reuse, got (%s,%s) vs (%s,%s)", id1, raw1, id2, raw2)
	}
	if !strings.HasSuffix(raw1, "/deploy.sh") {
		t.Fatalf("expected filename suffix on raw_url, got %s", raw1)
	}

	// 2. Script direct raw link serves UTF-8 text/plain inline with sandbox CSP & CORS *
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, raw1, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d", raw1, rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("deploy.sh expected text/plain, got %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "echo hello cubby") {
		t.Fatalf("deploy.sh body mismatch: %q", rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("deploy.sh expected inline disposition, got %q", rec.Header().Get("Content-Disposition"))
	}

	// 3. Updating file in place is reflected immediately at the SAME direct link
	_ = os.WriteFile(filepath.Join(mountDir, "deploy.sh"), []byte("#!/usr/bin/env bash\necho v2\n"), 0o644)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, raw1, nil))
	if !strings.Contains(rec.Body.String(), "echo v2") {
		t.Fatalf("updated deploy.sh not reflected at same direct URL: %q", rec.Body.String())
	}

	// 4. Custom slug (e.g. init.sh) works via PATCH /api/shares/{id} and GET /r/init.sh
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/shares/"+id1, strings.NewReader(`{"slug":"init.sh"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("X-Cubby", "1")
	patchReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, patchReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH slug init.sh failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/r/init.sh", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "echo v2") {
		t.Fatalf("GET /r/init.sh failed: %d %q", rec.Code, rec.Body.String())
	}

	// 5. Markdown returns text/markdown; charset=utf-8
	_, _, mdRaw := ensureDirect("guide.md")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, mdRaw, nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Fatalf("guide.md expected text/markdown, got %q", ct)
	}

	// 6. Security: evil.html and evil.svg MUST NEVER be served as text/html or image/svg+xml
	for _, fname := range []string{"evil.html", "evil.svg"} {
		_, _, rawU := ensureDirect(fname)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, rawU, nil))
		ct := rec.Header().Get("Content-Type")
		if !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("%s MUST be served as text/plain to prevent XSS, got %q", fname, ct)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
			t.Fatalf("%s missing sandbox CSP: %q", fname, csp)
		}
	}

	// 7. Video direct link returns video/mp4 inline + supports HTTP Range (206 Partial Content)
	_, _, mp4Raw := ensureDirect("clip.mp4")
	rangeReq := httptest.NewRequest(http.MethodGet, mp4Raw, nil)
	rangeReq.Header.Set("Range", "bytes=0-15")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, rangeReq)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("clip.mp4 Range request expected 206, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("clip.mp4 expected video/mp4, got %q", ct)
	}
	if len(rec.Body.Bytes()) != 16 {
		t.Fatalf("clip.mp4 Range expected 16 bytes, got %d", len(rec.Body.Bytes()))
	}

	// 8. Binary archive forces attachment disposition
	_, _, zipRaw := ensureDirect("bundle.zip")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, zipRaw, nil))
	if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("bundle.zip expected attachment disposition, got %q", rec.Header().Get("Content-Disposition"))
	}

	// 9. Revoking share immediately kills the direct link (404)
	revReq := httptest.NewRequest(http.MethodPatch, "/api/shares/"+id1, strings.NewReader(`{"revoked":true}`))
	revReq.Header.Set("Content-Type", "application/json")
	revReq.Header.Set("X-Cubby", "1")
	revReq.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, revReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/r/init.sh", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("revoked direct link expected 404, got %d", rec.Code)
	}
}
