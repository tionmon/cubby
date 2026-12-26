package httpapi

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/share"
)

func TestHandleLLMsTxtPublicOnlyAndNoLeaks(t *testing.T) {
	srv, db, _, shSvc, mountDir, cleanup := newTestStack(t)
	defer cleanup()

	ctx := context.Background()
	admin, err := db.GetUserByUsername(ctx, "admin")
	if err != nil || admin == nil {
		t.Fatalf("failed to load admin user: %v", err)
	}
	adminP := access.Principal{UserID: admin.ID, Username: admin.Username, Role: "admin"}

	// Seed files inside a distinctively named nested folder so we can assert the internal path NEVER leaks.
	internalDir := filepath.Join(mountDir, "internal-vault-xyz")
	_ = os.MkdirAll(internalDir, 0o755)
	_ = os.WriteFile(filepath.Join(internalDir, "deploy.sh"), []byte("#!/usr/bin/env bash\necho deploy\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "init.sh"), []byte("#!/bin/sh\necho init\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "guide.md"), []byte("# Runbook\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "Makefile"), []byte("all:\n\techo ok\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "bundle.zip"), []byte("PK\x03\x04zip"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "pw_secret.sh"), []byte("echo pw\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "revoked_secret.sh"), []byte("echo rev\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "expired_secret.sh"), []byte("echo exp\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "exhausted_secret.sh"), []byte("echo exh\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "code_secret.sh"), []byte("echo code\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "multi_a.sh"), []byte("echo a\n"), 0o644)
	_ = os.WriteFile(filepath.Join(internalDir, "multi_b.sh"), []byte("echo b\n"), 0o644)

	// 1. Memos: public (pinned & regular), archived public, private, protected
	pubPinned, err := srv.memoSvc.Create(ctx, adminP, memo.CreateReq{
		Content:    "# Production Ops Cheatsheet #ops #deploy\nDetails here.",
		Visibility: "public",
		Pinned:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pubRegular, err := srv.memoSvc.Create(ctx, adminP, memo.CreateReq{
		Content:    "Homelab backup checklist #backup",
		Visibility: "public",
	})
	if err != nil {
		t.Fatal(err)
	}
	pubArchived, err := srv.memoSvc.Create(ctx, adminP, memo.CreateReq{
		Content:    "SECRET_ARCHIVED_MEMO_TOKEN #old",
		Visibility: "public",
	})
	if err != nil {
		t.Fatal(err)
	}
	archived := true
	if _, err := srv.memoSvc.Update(ctx, adminP, pubArchived.ID, memo.UpdateReq{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.memoSvc.Create(ctx, adminP, memo.CreateReq{
		Content:    "SECRET_PRIVATE_MEMO_TOKEN #private",
		Visibility: "private",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.memoSvc.Create(ctx, adminP, memo.CreateReq{
		Content:    "SECRET_PROTECTED_MEMO_TOKEN #team",
		Visibility: "protected",
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Public eligible direct-link scripts & docs
	deployShare, err := shSvc.EnsureDirectLink(ctx, adminP, "home", "internal-vault-xyz/deploy.sh")
	if err != nil {
		t.Fatal(err)
	}
	initShare, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:    "link",
		MountID: "home",
		Path:    "internal-vault-xyz/init.sh",
		Slug:    "init.sh",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = initShare
	if _, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:    "link",
		Title:   "Ops Runbook",
		MountID: "home",
		Path:    "internal-vault-xyz/guide.md",
		Slug:    "runbook",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := shSvc.EnsureDirectLink(ctx, adminP, "home", "internal-vault-xyz/Makefile"); err != nil {
		t.Fatal(err)
	}

	// 3. Ineligible / private / unsafe shares that MUST NEVER appear
	// Binary archive (non-text)
	if _, err := shSvc.EnsureDirectLink(ctx, adminP, "home", "internal-vault-xyz/bundle.zip"); err != nil {
		t.Fatal(err)
	}
	// Password-protected script
	if _, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:     "link",
		MountID:  "home",
		Path:     "internal-vault-xyz/pw_secret.sh",
		Password: "top-secret-password",
	}); err != nil {
		t.Fatal(err)
	}
	// Revoked script
	revShare, err := shSvc.EnsureDirectLink(ctx, adminP, "home", "internal-vault-xyz/revoked_secret.sh")
	if err != nil {
		t.Fatal(err)
	}
	revTrue := true
	if err := shSvc.UpdateShare(ctx, revShare.ID, admin.ID, true, nil, nil, &revTrue, nil); err != nil {
		t.Fatal(err)
	}
	// Expired script (backdate expires_at)
	expShare, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:          "link",
		MountID:       "home",
		Path:          "internal-vault-xyz/expired_secret.sh",
		ExpireSeconds: 3600,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteExec(ctx, "UPDATE shares SET expires_at = ? WHERE id = ?", time.Now().Unix()-120, expShare.ID); err != nil {
		t.Fatal(err)
	}
	// Download-exhausted script
	exhShare, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:         "link",
		MountID:      "home",
		Path:         "internal-vault-xyz/exhausted_secret.sh",
		MaxDownloads: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shSvc.ConsumeDownload(ctx, exhShare.ID); err != nil {
		t.Fatal(err)
	}
	// Pickup code share (kind='code')
	if _, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:    "code",
		MountID: "home",
		Path:    "internal-vault-xyz/code_secret.sh",
	}); err != nil {
		t.Fatal(err)
	}
	// Multi-file link share (COUNT(*) = 2)
	if _, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:    "link",
		MountID: "home",
		Paths:   []string{"internal-vault-xyz/multi_a.sh", "internal-vault-xyz/multi_b.sh"},
	}); err != nil {
		t.Fatal(err)
	}
	// Dropzone share
	if _, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:    "dropzone",
		Title:   "SECRET_DROPZONE_TITLE",
		MountID: "home",
		Path:    "dropzone-secret-folder",
	}); err != nil {
		t.Fatal(err)
	}

	// Call handleLLMsTxt directly
	req := httptest.NewRequest(http.MethodGet, "http://cubby.test/llms.txt", nil)
	rec := httptest.NewRecorder()
	srv.handleLLMsTxt(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=30" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}

	body := rec.Body.String()

	// Must contain public memos & tags & endpoints
	mustContain := []string{
		"[Production Ops Cheatsheet #ops #deploy](http://cubby.test/m/" + pubPinned.UID + ".md)",
		"#ops #deploy",
		"[Homelab backup checklist #backup](http://cubby.test/m/" + pubRegular.UID + ".md)",
		"[deploy.sh](http://cubby.test/r/" + deployShare.ID + "/deploy.sh)",
		"[init.sh](http://cubby.test/r/init.sh)",
		"[guide.md](http://cubby.test/r/runbook/guide.md)",
		"[Makefile](http://cubby.test/r/",
		"http://cubby.test/mcp",
		"http://cubby.test/dav/",
	}
	for _, want := range mustContain {
		if !strings.Contains(body, want) {
			t.Errorf("expected /llms.txt to contain %q\n--- body ---\n%s", want, body)
		}
	}

	// Pinned memo must appear before non-pinned memo
	if strings.Index(body, pubPinned.UID) > strings.Index(body, pubRegular.UID) {
		t.Errorf("expected pinned memo to appear before regular memo")
	}

	// Must NEVER contain private, protected, archived, passworded, revoked, expired, exhausted, code, multi-file, dropzone, binary, or internal paths
	mustNotContain := []string{
		"SECRET_PRIVATE_MEMO_TOKEN",
		"SECRET_PROTECTED_MEMO_TOKEN",
		"SECRET_ARCHIVED_MEMO_TOKEN",
		pubArchived.UID,
		"pw_secret.sh",
		"revoked_secret.sh",
		"expired_secret.sh",
		"exhausted_secret.sh",
		"code_secret.sh",
		"multi_a.sh",
		"multi_b.sh",
		"bundle.zip",
		"SECRET_DROPZONE_TITLE",
		"dropzone-secret-folder",
		"internal-vault-xyz",
		"/r/init.sh/init.sh", // slug containing a dot must render as /r/<slug> without duplicate filename
	}
	for _, forbidden := range mustNotContain {
		if strings.Contains(body, forbidden) {
			t.Errorf("SECURITY LEAK: /llms.txt MUST NOT contain %q\n--- body ---\n%s", forbidden, body)
		}
	}
}

func TestHandleLLMsTxtBaseURLResolution(t *testing.T) {
	srv, _, _, _, _, cleanup := newTestStack(t)
	defer cleanup()

	t.Run("configured PublicURL wins", func(t *testing.T) {
		srv.cfg.PublicURL = "https://hub.example.org/"
		req := httptest.NewRequest(http.MethodGet, "http://internal.local/llms.txt", nil)
		rec := httptest.NewRecorder()
		srv.handleLLMsTxt(rec, req)
		body := rec.Body.String()
		if !strings.Contains(body, "https://hub.example.org/mcp") || !strings.Contains(body, "https://hub.example.org/dav/") {
			t.Fatalf("expected PublicURL base in body, got:\n%s", body)
		}
	})

	t.Run("X-Forwarded-Proto https", func(t *testing.T) {
		srv.cfg.PublicURL = ""
		req := httptest.NewRequest(http.MethodGet, "http://proxy.example.com/llms.txt", nil)
		req.Header.Set("X-Forwarded-Proto", "https, http")
		rec := httptest.NewRecorder()
		srv.handleLLMsTxt(rec, req)
		body := rec.Body.String()
		if !strings.Contains(body, "https://proxy.example.com/mcp") {
			t.Fatalf("expected https via X-Forwarded-Proto, got:\n%s", body)
		}
	})

	t.Run("direct TLS request", func(t *testing.T) {
		srv.cfg.PublicURL = ""
		req := httptest.NewRequest(http.MethodGet, "https://tls.example.com/llms.txt", nil)
		req.TLS = &tls.ConnectionState{}
		rec := httptest.NewRecorder()
		srv.handleLLMsTxt(rec, req)
		body := rec.Body.String()
		if !strings.Contains(body, "https://tls.example.com/mcp") {
			t.Fatalf("expected https via r.TLS, got:\n%s", body)
		}
	})

	t.Run("HEAD returns headers with empty body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodHead, "http://cubby.test/llms.txt", nil)
		rec := httptest.NewRecorder()
		srv.handleLLMsTxt(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("expected 200 empty body for HEAD, got code=%d len=%d", rec.Code, rec.Body.Len())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
			t.Fatalf("unexpected Content-Type on HEAD: %q", ct)
		}
	})
}
