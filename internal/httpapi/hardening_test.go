package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/share"
)

func TestTokenScopesPrivilegeEscalationAndAuthHardening(t *testing.T) {
	srv, db, authSvc, shSvc, _, cleanup := newTestStack(t)
	defer cleanup()

	ctx := context.Background()
	admin, _ := db.GetUserByUsername(ctx, "admin")
	bob, _ := db.GetUserByUsername(ctx, "bob")
	adminTok, _, _ := authSvc.CreateSession(ctx, admin, "127.0.0.1", "test")
	bobTok, _, _ := authSvc.CreateSession(ctx, bob, "127.0.0.1", "test")

	// 1. Reject wildcard "*" and unknown scopes in handleCreateToken
	for _, badBody := range []string{`{"name":"wild","scopes":["*"]}`, `{"name":"adm","scopes":["admin"]}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/me/tokens", strings.NewReader(badBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cubby", "1")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/me/tokens %s expected 400, got %d (%s)", badBody, rec.Code, rec.Body.String())
		}
	}

	// 2. Mint a restricted files:read-only API token via session
	req := httptest.NewRequest(http.MethodPost, "/api/me/tokens", strings.NewReader(`{"name":"ro","scopes":["files:read"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cubby", "1")
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create ro token expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var tokResp struct {
		Token  string `json:"token"`
		Record struct {
			ID int64 `json:"id"`
		} `json:"record"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokResp)

	// 3. Token-authenticated request MUST NOT create or delete tokens (403)
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/me/tokens", `{"name":"esc","scopes":["files:write"]}`},
		{http.MethodDelete, fmt.Sprintf("/api/me/tokens/%d", tokResp.Record.ID), ""},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+tokResp.Token)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("token-auth %s %s expected 403, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 4. files:read-only token MUST get 403 on share, inbox, and memo endpoints
	adminP := access.Principal{UserID: admin.ID, Username: admin.Username, Role: "admin"}
	sh, _ := shSvc.Create(ctx, adminP, share.CreateReq{Kind: "code", TextContent: "hi"})
	inItem, _ := shSvc.AddInboxItem(ctx, share.InboxItem{Source: "guest", MountID: "home", Path: "ok.txt", Name: "ok.txt"})
	scopedCases := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/shares", ""},
		{http.MethodPost, "/api/shares", `{"kind":"code","text_content":"x"}`},
		{http.MethodPatch, "/api/shares/" + sh.ID, `{"title":"x"}`},
		{http.MethodDelete, "/api/shares/" + sh.ID, ""},
		{http.MethodPost, "/api/shares/" + sh.ID + "/upload", ""},
		{http.MethodGet, "/api/inbox", ""},
		{http.MethodPost, fmt.Sprintf("/api/inbox/%d/read", inItem.ID), ""},
		{http.MethodDelete, fmt.Sprintf("/api/inbox/%d", inItem.ID), ""},
		{http.MethodPost, fmt.Sprintf("/api/inbox/%d/archive", inItem.ID), `{"mount_id":"home"}`},
		{http.MethodPost, fmt.Sprintf("/api/inbox/%d/attach", inItem.ID), `{}`},
		{http.MethodGet, "/api/memos", ""},
		{http.MethodPost, "/api/memos", `{"content":"hi"}`},
		{http.MethodPost, "/api/memos/upload", ""},
	}
	for _, tc := range scopedCases {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+tokResp.Token)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("files:read token %s %s expected 403, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// 5. Low-priv user bob MUST get 403 on LAN peer management & accept/reject
	lanAdminCases := []struct{ method, path, body string }{
		{http.MethodPost, "/api/lan/devices", `{"ip":"192.168.1.50","port":53317}`},
		{http.MethodDelete, "/api/lan/devices/fake-id", ""},
		{http.MethodPost, "/api/lan/requests/fake-id/accept", ""},
		{http.MethodPost, "/api/lan/requests/fake-id/reject", ""},
	}
	for _, tc := range lanAdminCases {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: bobTok})
		r.Header.Set("X-Cubby", "1")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("low-priv bob %s %s expected 403, got %d", tc.method, tc.path, w.Code)
		}
	}

	// 6. Failed Authorization header MUST NOT fall back to valid session cookie
	for _, hdr := range []string{"Bearer cby_invalid_token", "Basic YWRtaW46d3JvbmdwYXNz", "Garbage value"} {
		r := httptest.NewRequest(http.MethodGet, "/api/shares", nil)
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
		r.Header.Set("Authorization", hdr)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("invalid Authorization %q fell back to session cookie (got %d, want 401)", hdr, w.Code)
		}
	}

	// 7. Basic Auth failed attempts MUST hit LoginLimiter and trigger ban
	for i := 0; i < 12; i++ {
		r := httptest.NewRequest(http.MethodGet, "/api/shares", nil)
		r.RemoteAddr = "198.51.100.77:12345"
		r.SetBasicAuth("admin", "wrongpass")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("bad basic auth expected 401, got %d", w.Code)
		}
	}
	// After 10+ failures, even VALID Basic Auth from that IP MUST be rejected by LoginLimiter!
	rBanned := httptest.NewRequest(http.MethodGet, "/api/shares", nil)
	rBanned.RemoteAddr = "198.51.100.77:12345"
	rBanned.SetBasicAuth("admin", "adminpass123")
	wBanned := httptest.NewRecorder()
	srv.ServeHTTP(wBanned, rBanned)
	if wBanned.Code != http.StatusUnauthorized {
		t.Fatalf("expected banned IP Basic Auth to be rejected (401), got %d", wBanned.Code)
	}
}

func TestDownloadCountingBurnAfterReadingAndZipFinalDownload(t *testing.T) {
	srv, db, _, shSvc, _, cleanup := newTestStack(t)
	defer cleanup()

	ctx := context.Background()
	admin, _ := db.GetUserByUsername(ctx, "admin")
	adminP := access.Principal{UserID: admin.ID, Username: admin.Username, Role: "admin"}

	// 1. Single-file share with max_downloads=1: HEAD does not consume, Range bytes=0- DOES consume!
	shFile, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:         "link",
		MountID:      "home",
		Path:         "ok.txt",
		MaxDownloads: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// HEAD /r/{id} must NOT burn download
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/r/"+shFile.ID, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("HEAD /r/%s expected 200, got %d", shFile.ID, w.Code)
	}
	// HEAD /api/public/s/{id}/file/{item} must NOT burn download
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodHead, fmt.Sprintf("/api/public/s/%s/file/%d", shFile.ID, shFile.Items[0].ID), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("HEAD share item expected 200, got %d", w.Code)
	}
	// GET with Range: bytes=0-3 MUST burn the single allowed download
	rRange := httptest.NewRequest(http.MethodGet, "/r/"+shFile.ID, nil)
	rRange.Header.Set("Range", "bytes=0-3")
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, rRange)
	if w.Code != http.StatusPartialContent || w.Body.String() != "safe" {
		t.Fatalf("Range bytes=0-3 expected 206 'safe', got %d %q", w.Code, w.Body.String())
	}
	// Subsequent GET MUST return 410 Gone
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/r/"+shFile.ID, nil))
	if w.Code != http.StatusGone {
		t.Fatalf("expected 410 after Range bytes=0- consumed final download, got %d", w.Code)
	}

	// 2. Item-based share ZIP with max_downloads=1 MUST succeed on its final allowed download!
	shZip, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:         "code",
		Title:        "one-shot-zip",
		MaxDownloads: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shSvc.AddManagedFile(ctx, shZip.ID, "a.txt", 5, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/s/"+shZip.ID+"/zip", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("final allowed ZIP download failed: %d %s", w.Code, w.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != "a.txt" {
		t.Fatalf("invalid zip payload: err=%v files=%d", err, len(zr.File))
	}
	// Second ZIP attempt must fail with 410 Gone
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/s/"+shZip.ID+"/zip", nil))
	if w.Code != http.StatusGone {
		t.Fatalf("second ZIP download expected 410, got %d", w.Code)
	}

	// 3. Text-only burn-after-reading via GET /api/public/s/{token} MUST consume 1 retrieval!
	shText, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:         "link",
		Title:        "burn-text",
		TextContent:  "top secret once",
		MaxDownloads: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/s/"+shText.ID, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "top secret once") {
		t.Fatalf("first text info fetch failed: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/s/"+shText.ID, nil))
	if w.Code != http.StatusGone {
		t.Fatalf("second text info fetch expected 410 Gone, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestGuestSendDropzoneSessionRevocationAndMiscFixes(t *testing.T) {
	srv, db, authSvc, shSvc, mountDir, cleanup := newTestStack(t)
	defer cleanup()

	ctx := context.Background()
	admin, _ := db.GetUserByUsername(ctx, "admin")
	bob, _ := db.GetUserByUsername(ctx, "bob")
	adminTok, _, _ := authSvc.CreateSession(ctx, admin, "127.0.0.1", "test")
	bobTok, _, _ := authSvc.CreateSession(ctx, bob, "127.0.0.1", "test")
	adminP := access.Principal{UserID: admin.ID, Username: admin.Username, Role: "admin"}

	// 1. Guest upload with form fields arriving AFTER file part + quota enforcement
	_ = db.SetSetting(ctx, "guest.upload_enabled", "true")
	_ = db.SetSetting(ctx, "guest.max_file_size", "50")
	_ = db.SetSetting(ctx, "guest.quota", "80")

	makeMultipart := func(parts []struct{ field, filename, val string }) (*bytes.Buffer, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for _, pt := range parts {
			if pt.filename != "" {
				fw, _ := mw.CreateFormFile(pt.field, pt.filename)
				_, _ = io.WriteString(fw, pt.val)
			} else {
				_ = mw.WriteField(pt.field, pt.val)
			}
		}
		_ = mw.Close()
		return &buf, mw.FormDataContentType()
	}

	// File part FIRST, metadata fields AFTER!
	body, ct := makeMultipart([]struct{ field, filename, val string }{
		{"file", "note.txt", strings.Repeat("A", 40)},
		{"title", "", "Late Title"},
		{"text", "", "Late Note"},
		{"sender", "", "Alice Guest"},
		{"max_downloads", "", "2"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/public/send", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("guest send failed: %d %s", rec.Code, rec.Body.String())
	}
	var guestSh share.Share
	_ = json.Unmarshal(rec.Body.Bytes(), &guestSh)
	if guestSh.Title != "Late Title" || guestSh.TextContent != "Late Note" || guestSh.MaxDownloads == nil || *guestSh.MaxDownloads != 2 {
		t.Fatalf("trailing form fields not honored: %+v", guestSh)
	}
	inboxItems, _ := shSvc.ListInbox(ctx, admin.ID, true, "guest")
	if len(inboxItems) != 1 || inboxItems[0].Sender != "Alice Guest" || inboxItems[0].Note != "Late Note" {
		t.Fatalf("guest inbox missing trailing sender/note: %+v", inboxItems)
	}

	// Second guest send of 45 bytes (40 + 45 = 85 > quota 80) MUST fail 413!
	bodyOver, ctOver := makeMultipart([]struct{ field, filename, val string }{
		{"file", "big.txt", strings.Repeat("B", 45)},
	})
	reqOver := httptest.NewRequest(http.MethodPost, "/api/public/send", bodyOver)
	reqOver.Header.Set("Content-Type", ctOver)
	recOver := httptest.NewRecorder()
	srv.ServeHTTP(recOver, reqOver)
	if recOver.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("guest send over quota expected 413, got %d (%s)", recOver.Code, recOver.Body.String())
	}

	// 2. Dropzone: unique filenames (no overwrite), MaxFileSize & MaxTotalSize cleanup
	drop, err := shSvc.Create(ctx, adminP, share.CreateReq{
		Kind:         "dropzone",
		MountID:      "home",
		Path:         "drop_test",
		MaxFileSize:  20,
		MaxTotalSize: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Submit dup.txt twice (12 bytes each = 24 <= 30) -> both saved with distinct names!
	for _, payload := range []string{"first-payld1", "secnd-payld2"} {
		b, c := makeMultipart([]struct{ field, filename, val string }{
			{"file", "dup.txt", payload},
			{"sender", "", "Submitter"},
		})
		r := httptest.NewRequest(http.MethodPost, "/api/public/d/"+drop.ID+"/submit", b)
		r.Header.Set("Content-Type", c)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("dropzone submit failed: %d %s", w.Code, w.Body.String())
		}
	}
	entries, _ := os.ReadDir(filepath.Join(mountDir, "drop_test"))
	if len(entries) != 2 {
		t.Fatalf("expected 2 unique files in drop_test (no overwrite), got %d", len(entries))
	}
	// Submit 10 bytes (24 + 10 = 34 > MaxTotalSize 30) -> 413 and still only 2 files on disk!
	bOverTotal, cOverTotal := makeMultipart([]struct{ field, filename, val string }{
		{"file", "overtotal.txt", "0123456789"},
	})
	rOverTotal := httptest.NewRequest(http.MethodPost, "/api/public/d/"+drop.ID+"/submit", bOverTotal)
	rOverTotal.Header.Set("Content-Type", cOverTotal)
	wOverTotal := httptest.NewRecorder()
	srv.ServeHTTP(wOverTotal, rOverTotal)
	if wOverTotal.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("dropzone over MaxTotalSize expected 413, got %d (%s)", wOverTotal.Code, wOverTotal.Body.String())
	}
	entriesAfter, _ := os.ReadDir(filepath.Join(mountDir, "drop_test"))
	if len(entriesAfter) != 2 {
		t.Fatalf("oversized dropzone file must not remain on disk, got %d files", len(entriesAfter))
	}

	// 3. Admin user update: short password -> 400; password reset & disable revoke all user sessions
	rShort := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/admin/users/%d", bob.ID), strings.NewReader(`{"password":"123"}`))
	rShort.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	rShort.Header.Set("X-Cubby", "1")
	wShort := httptest.NewRecorder()
	srv.ServeHTTP(wShort, rShort)
	if wShort.Code != http.StatusBadRequest {
		t.Fatalf("short password expected 400, got %d", wShort.Code)
	}

	// Verify bob's session works BEFORE password reset
	rCheck := httptest.NewRequest(http.MethodGet, "/api/me/stars", nil)
	rCheck.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: bobTok})
	wCheck := httptest.NewRecorder()
	srv.ServeHTTP(wCheck, rCheck)
	if wCheck.Code != http.StatusOK {
		t.Fatalf("bob session should work before reset, got %d", wCheck.Code)
	}

	// Admin resets bob's password -> bob's session MUST be revoked!
	rReset := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/admin/users/%d", bob.ID), strings.NewReader(`{"password":"newpassword123"}`))
	rReset.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	rReset.Header.Set("X-Cubby", "1")
	wReset := httptest.NewRecorder()
	srv.ServeHTTP(wReset, rReset)
	if wReset.Code != http.StatusOK {
		t.Fatalf("password reset expected 200, got %d", wReset.Code)
	}
	rCheck2 := httptest.NewRequest(http.MethodGet, "/api/me/stars", nil)
	rCheck2.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: bobTok})
	wCheck2 := httptest.NewRecorder()
	srv.ServeHTTP(wCheck2, rCheck2)
	if wCheck2.Code != http.StatusUnauthorized {
		t.Fatalf("bob old session should be revoked after password reset, got %d", wCheck2.Code)
	}

	// Create new session for bob, then disable bob -> session revoked from DB too!
	bobTok2, _, _ := authSvc.CreateSession(ctx, bob, "127.0.0.1", "test2")
	rDisable := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/admin/users/%d", bob.ID), strings.NewReader(`{"disabled":true}`))
	rDisable.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	rDisable.Header.Set("X-Cubby", "1")
	wDisable := httptest.NewRecorder()
	srv.ServeHTTP(wDisable, rDisable)
	if wDisable.Code != http.StatusOK {
		t.Fatalf("disable user expected 200, got %d", wDisable.Code)
	}
	var sessCnt int
	_ = db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions WHERE user_id = ?", bob.ID).Scan(&sessCnt)
	if sessCnt != 0 {
		t.Fatalf("expected 0 sessions in DB after disabling user, got %d", sessCnt)
	}
	rCheck3 := httptest.NewRequest(http.MethodGet, "/api/me/stars", nil)
	rCheck3.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: bobTok2})
	wCheck3 := httptest.NewRecorder()
	srv.ServeHTTP(wCheck3, rCheck3)
	if wCheck3.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user session expected 401, got %d", wCheck3.Code)
	}

	// 4. Star path normalization on PUT / PATCH / DELETE with leading slash
	for _, tc := range []struct{ method, body string }{
		{http.MethodPut, `{"mount_id":"home","path":"/ok.txt","group_name":"g1"}`},
		{http.MethodPatch, `{"mount_id":"home","path":"/ok.txt","group_name":"g2"}`},
	} {
		r := httptest.NewRequest(tc.method, "/api/me/stars", strings.NewReader(tc.body))
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
		r.Header.Set("X-Cubby", "1")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s /api/me/stars failed: %d %s", tc.method, w.Code, w.Body.String())
		}
	}
	stars, _ := db.ListStars(ctx, admin.ID)
	if len(stars) != 1 || stars[0].GroupName != "g2" {
		t.Fatalf("expected star group updated to g2 via leading-slash path, got %+v", stars)
	}
	rDelStar := httptest.NewRequest(http.MethodDelete, "/api/me/stars", strings.NewReader(`{"mount_id":"home","path":"/ok.txt"}`))
	rDelStar.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	rDelStar.Header.Set("X-Cubby", "1")
	wDelStar := httptest.NewRecorder()
	srv.ServeHTTP(wDelStar, rDelStar)
	if wDelStar.Code != http.StatusOK {
		t.Fatalf("DELETE /api/me/stars failed: %d", wDelStar.Code)
	}
	stars, _ = db.ListStars(ctx, admin.ID)
	if len(stars) != 0 {
		t.Fatalf("expected star removed via leading-slash path, got %+v", stars)
	}

	// 5. Memo upload caps long filename stem <= 248 - len(ext) bytes
	longName := strings.Repeat("长文件名测试", 50) + ".png"
	bMemo, cMemo := makeMultipart([]struct{ field, filename, val string }{
		{"file", longName, "png-bytes"},
	})
	rMemo := httptest.NewRequest(http.MethodPost, "/api/memos/upload", bMemo)
	rMemo.Header.Set("Content-Type", cMemo)
	rMemo.Header.Set("X-Cubby", "1")
	rMemo.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	wMemo := httptest.NewRecorder()
	srv.ServeHTTP(wMemo, rMemo)
	if wMemo.Code != http.StatusCreated {
		t.Fatalf("long filename memo upload failed: %d %s", wMemo.Code, wMemo.Body.String())
	}
	var upMemo struct {
		Attachments []struct {
			Path string `json:"path"`
		} `json:"attachments"`
	}
	_ = json.Unmarshal(wMemo.Body.Bytes(), &upMemo)
	if len(upMemo.Attachments) != 1 || len(filepath.Base(upMemo.Attachments[0].Path)) > 255 {
		t.Fatalf("expected capped filename <=255 bytes, got %+v", upMemo.Attachments)
	}

	// 6. handleShareDirectUpload uses CheckOwner (404 for nonexistent, 201 for owner)
	bShUp, cShUp := makeMultipart([]struct{ field, filename, val string }{{"file", "x.txt", "abc"}})
	rNoSh := httptest.NewRequest(http.MethodPost, "/api/shares/does-not-exist/upload", bShUp)
	rNoSh.Header.Set("Content-Type", cShUp)
	rNoSh.Header.Set("X-Cubby", "1")
	rNoSh.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: adminTok})
	wNoSh := httptest.NewRecorder()
	srv.ServeHTTP(wNoSh, rNoSh)
	if wNoSh.Code != http.StatusNotFound {
		t.Fatalf("upload to missing share expected 404, got %d", wNoSh.Code)
	}

	// 7. handleFSCopy via Guard.Copy works when user has PermRead on src dir and PermWrite on dst dir
	_ = os.MkdirAll(filepath.Join(mountDir, "ro_src"), 0o755)
	_ = os.MkdirAll(filepath.Join(mountDir, "rw_dst"), 0o755)
	_ = os.WriteFile(filepath.Join(mountDir, "ro_src", "doc.txt"), []byte("copy-me"), 0o644)
	carolHash, _ := auth.HashPassword("carolpass123")
	carol, err := db.CreateUser(ctx, "carol", carolHash, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.CreateACL(ctx, &carol.ID, "home", "/ro_src", uint8(access.PermRead))
	_, _ = db.CreateACL(ctx, &carol.ID, "home", "/rw_dst", uint8(access.PermRead|access.PermWrite))
	carolTok, _, _ := authSvc.CreateSession(ctx, carol, "127.0.0.1", "test")
	rCopy := httptest.NewRequest(http.MethodPost, "/api/fs/home/copy", strings.NewReader(`{"from":"ro_src/doc.txt","to":"rw_dst/doc.txt"}`))
	rCopy.Header.Set("X-Cubby", "1")
	rCopy.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: carolTok})
	wCopy := httptest.NewRecorder()
	srv.ServeHTTP(wCopy, rCopy)
	if wCopy.Code != http.StatusOK {
		t.Fatalf("handleFSCopy from ro_src to rw_dst failed: %d %s", wCopy.Code, wCopy.Body.String())
	}
	copied, err := os.ReadFile(filepath.Join(mountDir, "rw_dst", "doc.txt"))
	if err != nil || string(copied) != "copy-me" {
		t.Fatalf("copied file content mismatch: %q err=%v", string(copied), err)
	}
}
