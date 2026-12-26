package davserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/studio-b12/gowebdav"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

func TestWebDAVEndToEndAndCurlExtensions(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(mountDir, 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "home", Name: "home", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}
	cfg.AuthRules = []string{"admin:secretpass@/:rw"}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	srv := httptest.NewServer(New(g, authSvc))
	defer srv.Close()

	// Unauthenticated request gets 401 Basic challenge
	resp0, err := http.Get(srv.URL + "/dav/home/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp0.Body.Close()
	if resp0.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", resp0.StatusCode)
	}

	// gowebdav client tests: MKCOL, PUT, PROPFIND, COPY, MOVE, DELETE
	cli := gowebdav.NewClient(srv.URL+"/dav/home", "admin", "secretpass")
	if err := cli.MkdirAll("/docs/sub", 0o755); err != nil {
		t.Fatalf("MKCOL failed: %v", err)
	}
	if err := cli.Write("/docs/sub/hello.txt", []byte("hello webdav world!"), 0o644); err != nil {
		t.Fatalf("PUT failed: %v", err)
	}
	if err := cli.Copy("/docs/sub/hello.txt", "/docs/copy.txt", true); err != nil {
		t.Fatalf("COPY failed: %v", err)
	}
	if err := cli.Rename("/docs/copy.txt", "/docs/moved.txt", true); err != nil {
		t.Fatalf("MOVE failed: %v", err)
	}
	infos, err := cli.ReadDir("/docs")
	if err != nil || len(infos) < 2 {
		t.Fatalf("PROPFIND ReadDir failed: %v %+v", err, infos)
	}

	// Range GET test
	reqRange, _ := http.NewRequest(http.MethodGet, srv.URL+"/dav/home/docs/moved.txt", nil)
	reqRange.SetBasicAuth("admin", "secretpass")
	reqRange.Header.Set("Range", "bytes=6-11")
	respR, err := http.DefaultClient.Do(reqRange)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(respR.Body)
	_ = respR.Body.Close()
	if respR.StatusCode != http.StatusPartialContent || string(part) != "webdav" {
		t.Fatalf("Range GET failed: %d %q", respR.StatusCode, part)
	}

	// curl ?zip extension
	reqZip, _ := http.NewRequest(http.MethodGet, srv.URL+"/dav/home/docs?zip", nil)
	reqZip.SetBasicAuth("admin", "secretpass")
	respZ, err := http.DefaultClient.Do(reqZip)
	if err != nil {
		t.Fatal(err)
	}
	zbytes, _ := io.ReadAll(respZ.Body)
	_ = respZ.Body.Close()
	zr, err := zip.NewReader(bytes.NewReader(zbytes), int64(len(zbytes)))
	if err != nil || len(zr.File) != 2 {
		t.Fatalf("?zip failed: err=%v files=%d", err, len(zr.File))
	}

	// curl ?q= search extension
	reqQ, _ := http.NewRequest(http.MethodGet, srv.URL+"/dav/home/?q=moved", nil)
	reqQ.SetBasicAuth("admin", "secretpass")
	respQ, err := http.DefaultClient.Do(reqQ)
	if err != nil {
		t.Fatal(err)
	}
	var qres struct {
		Entries []map[string]any `json:"entries"`
	}
	_ = json.NewDecoder(respQ.Body).Decode(&qres)
	_ = respQ.Body.Close()
	if len(qres.Entries) != 1 {
		t.Fatalf("?q= search expected 1 hit, got %d", len(qres.Entries))
	}

	// DELETE
	if err := cli.Remove("/docs/moved.txt"); err != nil {
		t.Fatalf("DELETE failed: %v", err)
	}
}

func TestWebDAVSecurityRateLimitNoCookieFallbackAndROToRWCopy(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(filepath.Join(mountDir, "ro"), 0o755)
	_ = os.MkdirAll(filepath.Join(mountDir, "rw"), 0o755)
	_ = os.WriteFile(filepath.Join(mountDir, "ro", "src.txt"), []byte("from-ro"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "home", Name: "home", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}
	cfg.AuthRules = []string{
		"admin:adminpass@/:rw",
		"bob:bobpass@/ro:r,/rw:rw",
	}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	srv := httptest.NewServer(New(g, authSvc))
	defer srv.Close()

	admin, _ := db.GetUserByUsername(ctx, "admin")
	adminSess, _, _ := authSvc.CreateSession(ctx, admin, "127.0.0.1", "test")

	// 1. Invalid Authorization header MUST NOT fall back to valid session cookie!
	reqBadAuth := httptest.NewRequest(http.MethodGet, "/dav/home/ro/src.txt", nil)
	reqBadAuth.RemoteAddr = "198.51.100.10:1234"
	reqBadAuth.SetBasicAuth("admin", "wrongpass")
	reqBadAuth.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminSess})
	recBad := httptest.NewRecorder()
	New(g, authSvc).ServeHTTP(recBad, reqBadAuth)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when Basic Auth is invalid even with valid cookie, got %d", recBad.Code)
	}

	// 2. Repeated invalid Basic Auth password attempts hit LoginLimiter and return 429!
	davHandler := New(g, authSvc)
	got429 := false
	for i := 0; i < 15; i++ {
		req := httptest.NewRequest(http.MethodGet, "/dav/home/ro/src.txt", nil)
		req.RemoteAddr = "198.51.100.20:1234"
		req.SetBasicAuth("bob", "wrongpass")
		rec := httptest.NewRecorder()
		davHandler.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected 429 Too Many Requests after repeated Basic Auth failures")
	}

	// 3. Valid cached Basic Auth succeeds repeatedly (>20 requests) without tripping LoginLimiter
	for i := 0; i < 20; i++ {
		req := httptest.NewRequest(http.MethodGet, "/dav/home/ro/src.txt", nil)
		req.RemoteAddr = "198.51.100.30:1234"
		req.SetBasicAuth("bob", "bobpass")
		rec := httptest.NewRecorder()
		davHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cached Basic Auth attempt %d failed with %d", i, rec.Code)
		}
	}

	// 4. COPY from RO dir to RW dir succeeds for bob, while COPY from RO dir to RO dir fails 403!
	bobCli := gowebdav.NewClient(srv.URL+"/dav/home", "bob", "bobpass")
	if err := bobCli.Copy("/ro/src.txt", "/rw/dst.txt", true); err != nil {
		t.Fatalf("WebDAV COPY from RO to RW failed: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(mountDir, "rw", "dst.txt")); err != nil || string(b) != "from-ro" {
		t.Fatalf("copied file content mismatch: %q %v", b, err)
	}
	if err := bobCli.Copy("/ro/src.txt", "/ro/dst2.txt", true); err == nil {
		t.Fatal("expected WebDAV COPY into RO dir to fail")
	}
}
