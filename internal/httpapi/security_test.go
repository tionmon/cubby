package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/davserver"
	"github.com/fipot/cubby/internal/localsend"
	"github.com/fipot/cubby/internal/mcpserver"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/thumb"
	"github.com/fipot/cubby/internal/upload"
	"github.com/fipot/cubby/internal/webassets"
)

func newTestStack(t *testing.T) (*Server, *store.DB, *auth.Service, *share.Service, string, func()) {
	t.Helper()
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(mountDir, 0o755)
	_ = os.WriteFile(filepath.Join(mountDir, "evil.html"), []byte("<script>alert(1)</script>"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "evil.svg"), []byte("<svg onload=alert(1)/>"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "ok.txt"), []byte("safe text"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "home", Name: "home", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	authSvc, err := auth.NewService(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	adminUser, err := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "adminpass123")
	if err != nil {
		t.Fatal(err)
	}
	// Create a low-privilege normal user with NO ACL grants
	lowHash, _ := auth.HashPassword("userpass123")
	_, err = db.CreateUser(ctx, "bob", lowHash, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = adminUser

	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	shSvc := share.New(db, g, authSvc, cfg)
	mmSvc := memo.New(db, g)
	tusSvc := upload.New(cfg.UploadsDir(), g, db)
	thSvc := thumb.New(cfg.ThumbsDir(), 50_000_000, 2, false)
	davSrv := davserver.New(g, authSvc)
	mcpSrv := mcpserver.New(cfg, authSvc, g, mmSvc, shSvc)
	lanSvc, _ := localsend.New(cfg, db, g, shSvc)

	srv := New(Deps{
		Config: cfg, DB: db, Auth: authSvc, OIDC: auth.NewOIDCManager(authSvc, db, cfg.OIDC),
		Guard: g, Share: shSvc, Memo: mmSvc, Upload: tusSvc, Thumb: thSvc,
		DAV: davSrv, MCP: mcpSrv, LocalSend: lanSvc, Assets: webassets.New(), Version: "test",
	})

	return srv, db, authSvc, shSvc, mountDir, func() {
		lanSvc.Stop()
		_ = g.Close()
		_ = db.Close()
	}
}

// TestRouteExhaustionSecurity verifies that EVERY sensitive route rejects unauthenticated,
// unauthorized low-privilege users, bad/expired share tokens, dropzone read attempts, and missing CSRF headers.
func TestRouteExhaustionSecurity(t *testing.T) {
	srv, db, authSvc, shSvc, _, cleanup := newTestStack(t)
	defer cleanup()

	ctx := context.Background()
	admin, _ := db.GetUserByUsername(ctx, "admin")
	bob, _ := db.GetUserByUsername(ctx, "bob")
	adminTok, _, _ := authSvc.CreateSession(ctx, admin, "127.0.0.1", "test")
	bobTok, _, _ := authSvc.CreateSession(ctx, bob, "127.0.0.1", "test")

	// Seed a dropzone share and an expired share
	adminP := access.Principal{UserID: admin.ID, Username: admin.Username, Role: "admin"}
	drop, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind: "dropzone", MountID: "home", Path: "drops",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	_, _ = db.WriteExec(ctx, `
		INSERT INTO shares(id, kind, mount_id, path, expires_at, revoked, created_at)
		VALUES('expired-tok', 'link', 'home', '', ?, 0, ?)
	`, now-60, now-120)

	// 1. Unauthenticated access MUST be rejected (401/403/404/410) on every protected route
	unauthCases := []struct {
		method string
		path   string
		body   string
	}{
		{"GET", "/api/fs/home/list", ""},
		{"GET", "/api/fs/home/stat?path=ok.txt", ""},
		{"GET", "/api/fs/home/raw?path=ok.txt", ""},
		{"GET", "/api/fs/home/zip?path=ok.txt", ""},
		{"POST", "/api/fs/home/mkdir", `{"path":"x"}`},
		{"POST", "/api/fs/home/delete", `{"paths":["ok.txt"]}`},
		{"PUT", "/api/fs/home/file?path=pwn.txt", "pwn"},
		{"GET", "/api/me/stars", ""},
		{"GET", "/api/me/recents", ""},
		{"GET", "/api/me/tokens", ""},
		{"POST", "/api/me/tokens", `{"name":"x"}`},
		{"GET", "/api/shares", ""},
		{"POST", "/api/shares", `{"kind":"code","text_content":"hi"}`},
		{"GET", "/api/inbox", ""},
		{"POST", "/api/memos", `{"content":"hi"}`},
		{"GET", "/api/search?q=ok", ""},
		{"GET", "/api/lan/devices", ""},
		{"POST", "/api/lan/send", `{}`},
		{"GET", "/api/admin/users", ""},
		{"POST", "/api/admin/users", `{}`},
		{"GET", "/api/admin/mounts", ""},
		{"GET", "/api/admin/acl", ""},
		{"GET", "/api/admin/settings", ""},
		{"GET", "/api/admin/metrics", ""},
		{"GET", "/api/admin/audit", ""},
		{"GET", "/dav/home/ok.txt", ""},
		{"POST", "/mcp", `{}`},
		// Bad share token
		{"GET", "/api/public/s/nonexistent-token", ""},
		{"GET", "/api/public/s/nonexistent-token/list", ""},
		{"GET", "/api/public/s/nonexistent-token/zip", ""},
		// Expired share token
		{"GET", "/api/public/s/expired-tok", ""},
		{"GET", "/api/public/s/expired-tok/list", ""},
		// Dropzone token MUST NOT be readable via share read endpoints!
		{"GET", "/api/public/s/" + drop.ID, ""},
		{"GET", "/api/public/s/" + drop.ID + "/list", ""},
		{"GET", "/api/public/s/" + drop.ID + "/raw?path=ok.txt", ""},
		{"GET", "/api/public/s/" + drop.ID + "/zip", ""},
		// Guest upload disabled by default
		{"POST", "/api/public/send", `{"text":"guest attempt"}`},
	}

	for _, tc := range unauthCases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 401 && rec.Code != 403 && rec.Code != 404 && rec.Code != 410 {
			t.Errorf("UNAUTH %s %s returned %d (expected 401/403/404/410), body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 2. Low-privilege user "bob" MUST receive 403 on all admin routes and unauthorized mounts
	bobCases := []struct {
		method string
		path   string
	}{
		{"GET", "/api/fs/home/list"},
		{"GET", "/api/fs/home/raw?path=ok.txt"},
		{"GET", "/api/admin/users"},
		{"GET", "/api/admin/mounts"},
		{"GET", "/api/admin/acl"},
		{"GET", "/api/admin/settings"},
		{"GET", "/api/admin/metrics"},
		{"GET", "/api/admin/audit"},
		{"PUT", "/api/lan/settings"},
	}
	for _, tc := range bobCases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: bobTok})
		req.Header.Set("X-Cubby", "1")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("LOW-PRIV %s %s returned %d (expected 403)", tc.method, tc.path, rec.Code)
		}
	}

	// 3. CSRF protection: cookie-auth mutating request WITHOUT X-Cubby: 1 MUST fail 403
	reqCSRF := httptest.NewRequest(http.MethodPost, "/api/fs/home/mkdir", bytes.NewBufferString(`{"path":"csrf-test"}`))
	reqCSRF.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	recCSRF := httptest.NewRecorder()
	srv.ServeHTTP(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on missing CSRF header, got %d", recCSRF.Code)
	}

	// 4. HTML and SVG files MUST NEVER be served inline same-origin, even with ?inline=1!
	for _, fname := range []string{"evil.html", "evil.svg"} {
		req := httptest.NewRequest(http.MethodGet, "/api/fs/home/raw?path="+fname+"&inline=1", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d", fname, rec.Code)
		}
		cd := rec.Header().Get("Content-Disposition")
		if !strings.HasPrefix(cd, "attachment;") {
			t.Errorf("%s MUST force attachment Content-Disposition, got %q", fname, cd)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "sandbox") {
			t.Errorf("%s MUST carry sandbox CSP, got %q", fname, csp)
		}
	}
}
