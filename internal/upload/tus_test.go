package upload

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestTusResumableUploadAndErrors(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "files")
	_ = os.MkdirAll(mountDir, 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "files", Name: "files", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	svc := New(cfg.UploadsDir(), g, db)
	svc.SetDefaultMaxSize(1024)

	admin := access.Principal{UserID: 1, Username: "admin", Role: "admin"}

	// 1. Oversize creation returns 413
	reqOver := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqOver.Header.Set("Tus-Resumable", "1.0.0")
	reqOver.Header.Set("Upload-Length", "2048")
	reqOver.Header.Set("Upload-Metadata", "target "+b64("mount")+",mount "+b64("files")+",path "+b64("big.bin"))
	recOver := httptest.NewRecorder()
	svc.HandleCreate(recOver, reqOver, admin)
	if recOver.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", recOver.Code)
	}

	// 2. Create 20-byte upload
	payload := []byte("0123456789abcdefghij")
	reqC := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqC.Header.Set("Tus-Resumable", "1.0.0")
	reqC.Header.Set("Upload-Length", strconv.Itoa(len(payload)))
	reqC.Header.Set("Upload-Metadata", "target "+b64("mount")+",mount "+b64("files")+",path "+b64("sub/resumed.txt"))
	recC := httptest.NewRecorder()
	svc.HandleCreate(recC, reqC, admin)
	if recC.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", recC.Code, recC.Body.String())
	}
	id := strings.TrimPrefix(recC.Header().Get("Location"), "/api/uploads/")

	// 3. First chunk (10 bytes)
	reqP1 := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+id, bytes.NewReader(payload[:10]))
	reqP1.Header.Set("Content-Type", "application/offset+octet-stream")
	reqP1.Header.Set("Upload-Offset", "0")
	recP1 := httptest.NewRecorder()
	svc.HandlePatch(recP1, reqP1, id)
	if recP1.Code != http.StatusNoContent || recP1.Header().Get("Upload-Offset") != "10" {
		t.Fatalf("patch 1 failed: %d offset=%s", recP1.Code, recP1.Header().Get("Upload-Offset"))
	}

	// 4. Wrong offset -> 409 Conflict
	reqBad := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+id, bytes.NewReader(payload[10:]))
	reqBad.Header.Set("Content-Type", "application/offset+octet-stream")
	reqBad.Header.Set("Upload-Offset", "5")
	recBad := httptest.NewRecorder()
	svc.HandlePatch(recBad, reqBad, id)
	if recBad.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d", recBad.Code)
	}

	// 5. HEAD resume check
	reqH := httptest.NewRequest(http.MethodHead, "/api/uploads/"+id, nil)
	recH := httptest.NewRecorder()
	svc.HandleHead(recH, reqH, id)
	if recH.Code != http.StatusOK || recH.Header().Get("Upload-Offset") != "10" {
		t.Fatalf("HEAD failed: %d offset=%s", recH.Code, recH.Header().Get("Upload-Offset"))
	}

	// 6. Second chunk finishes and writes final file
	reqP2 := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+id, bytes.NewReader(payload[10:]))
	reqP2.Header.Set("Content-Type", "application/offset+octet-stream")
	reqP2.Header.Set("Upload-Offset", "10")
	recP2 := httptest.NewRecorder()
	svc.HandlePatch(recP2, reqP2, id)
	if recP2.Code != http.StatusNoContent || recP2.Header().Get("Upload-Offset") != "20" {
		t.Fatalf("patch 2 failed: %d %s", recP2.Code, recP2.Body.String())
	}

	got, err := os.ReadFile(filepath.Join(mountDir, "sub", "resumed.txt"))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("final file mismatch: %q %v", got, err)
	}

	// 7. Termination cleans temp files
	reqC2 := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqC2.Header.Set("Upload-Length", "100")
	reqC2.Header.Set("Upload-Metadata", "target "+b64("mount")+",mount "+b64("files")+",path "+b64("cancel.bin"))
	recC2 := httptest.NewRecorder()
	svc.HandleCreate(recC2, reqC2, admin)
	id2 := strings.TrimPrefix(recC2.Header().Get("Location"), "/api/uploads/")

	reqDel := httptest.NewRequest(http.MethodDelete, "/api/uploads/"+id2, nil)
	recDel := httptest.NewRecorder()
	svc.HandleDelete(recDel, reqDel, id2)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on DELETE, got %d", recDel.Code)
	}
	if _, err := os.Stat(svc.partPath(id2)); !os.IsNotExist(err) {
		t.Fatal("expected part file removed on termination")
	}
}

func TestTusShareMemoAuthzAndFinalizeReverify(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	alice, err := db.CreateUser(ctx, "alice", "hash", "user", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.CreateUser(ctx, "bob", "hash", "user", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	_, err = db.WriteExec(ctx, `INSERT INTO shares(id, kind, owner_id, revoked, created_at) VALUES('sh-alice', 'link', ?, 0, ?)`, alice.ID, now)
	if err != nil {
		t.Fatal(err)
	}

	svc := New(cfg.UploadsDir(), g, db)
	anonP := access.Principal{IsAnonymous: true}
	aliceP := access.Principal{UserID: alice.ID, Username: "alice", Role: "user"}
	aliceNoSharesP := access.Principal{UserID: alice.ID, Username: "alice", Role: "user", Scopes: []string{"files:read"}}
	aliceNoMemosP := access.Principal{UserID: alice.ID, Username: "alice", Role: "user", Scopes: []string{"shares"}}
	bobP := access.Principal{UserID: bob.ID, Username: "bob", Role: "user"}

	// 1. Anonymous rejected for share and memo
	for _, md := range []string{
		"target " + b64("share") + ",share_id " + b64("sh-alice") + ",filename " + b64("a.txt"),
		"target " + b64("memo") + ",filename " + b64("a.txt"),
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
		req.Header.Set("Upload-Length", "5")
		req.Header.Set("Upload-Metadata", md)
		rec := httptest.NewRecorder()
		svc.HandleCreate(rec, req, anonP)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for anon upload (%s), got %d", md, rec.Code)
		}
	}

	// 2. Missing scope rejected (403)
	reqScope := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqScope.Header.Set("Upload-Length", "5")
	reqScope.Header.Set("Upload-Metadata", "target "+b64("share")+",share_id "+b64("sh-alice")+",filename "+b64("a.txt"))
	recScope := httptest.NewRecorder()
	svc.HandleCreate(recScope, reqScope, aliceNoSharesP)
	if recScope.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing shares scope, got %d", recScope.Code)
	}

	reqMemoScope := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqMemoScope.Header.Set("Upload-Length", "5")
	reqMemoScope.Header.Set("Upload-Metadata", "target "+b64("memo")+",filename "+b64("a.txt"))
	recMemoScope := httptest.NewRecorder()
	svc.HandleCreate(recMemoScope, reqMemoScope, aliceNoMemosP)
	if recMemoScope.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing memos scope, got %d", recMemoScope.Code)
	}

	// 3. Invalid share_id rejected (400)
	for _, badID := range []string{"", "../escape", "a/b", ".."} {
		req := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
		req.Header.Set("Upload-Length", "5")
		req.Header.Set("Upload-Metadata", "target "+b64("share")+",share_id "+b64(badID)+",filename "+b64("a.txt"))
		rec := httptest.NewRecorder()
		svc.HandleCreate(rec, req, aliceP)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad share_id %q, got %d", badID, rec.Code)
		}
	}

	// 4. Non-owner rejected (403) and missing share rejected (404)
	reqBob := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqBob.Header.Set("Upload-Length", "5")
	reqBob.Header.Set("Upload-Metadata", "target "+b64("share")+",share_id "+b64("sh-alice")+",filename "+b64("a.txt"))
	recBob := httptest.NewRecorder()
	svc.HandleCreate(recBob, reqBob, bobP)
	if recBob.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner share upload, got %d", recBob.Code)
	}

	reqMiss := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqMiss.Header.Set("Upload-Length", "5")
	reqMiss.Header.Set("Upload-Metadata", "target "+b64("share")+",share_id "+b64("no-such-share")+",filename "+b64("a.txt"))
	recMiss := httptest.NewRecorder()
	svc.HandleCreate(recMiss, reqMiss, aliceP)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent share, got %d", recMiss.Code)
	}

	// 5. Owner creates upload, then ownership changes before PATCH -> finalize must reject!
	reqOwn := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqOwn.Header.Set("Upload-Length", "5")
	reqOwn.Header.Set("Upload-Metadata", "target "+b64("share")+",share_id "+b64("sh-alice")+",filename "+b64("ok.txt"))
	recOwn := httptest.NewRecorder()
	svc.HandleCreate(recOwn, reqOwn, aliceP)
	if recOwn.Code != http.StatusCreated {
		t.Fatalf("expected 201 for owner share upload, got %d: %s", recOwn.Code, recOwn.Body.String())
	}
	upID := strings.TrimPrefix(recOwn.Header().Get("Location"), "/api/uploads/")

	// Transfer share ownership to bob before PATCH finalizes
	_, err = db.WriteExec(ctx, `UPDATE shares SET owner_id = ? WHERE id = 'sh-alice'`, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	reqPatch := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+upID, strings.NewReader("hello"))
	reqPatch.Header.Set("Content-Type", "application/offset+octet-stream")
	reqPatch.Header.Set("Upload-Offset", "0")
	recPatch := httptest.NewRecorder()
	svc.HandlePatch(recPatch, reqPatch, upID)
	if recPatch.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on finalize after ownership transfer, got %d: %s", recPatch.Code, recPatch.Body.String())
	}
}

func TestTusOnCompleteOrphanCleanupRetryZeroByteAndDropzoneQuota(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "files")
	_ = os.MkdirAll(filepath.Join(mountDir, "drops"), 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "files", Name: "files", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	svc := New(cfg.UploadsDir(), g, db)
	admin := access.Principal{UserID: 1, Username: "admin", Role: "admin"}

	// 1. Zero-byte upload emits X-Cubby-Upload-Result
	svc.OnComplete = func(ctx context.Context, meta *UploadMeta, size int64) (map[string]any, error) {
		return map[string]any{"zero": true, "path": meta.FinalPath, "size": size}, nil
	}
	reqZ := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqZ.Header.Set("Upload-Length", "0")
	reqZ.Header.Set("Upload-Metadata", "target "+b64("mount")+",mount "+b64("files")+",path "+b64("empty.txt"))
	recZ := httptest.NewRecorder()
	svc.HandleCreate(recZ, reqZ, admin)
	if recZ.Code != http.StatusCreated {
		t.Fatalf("zero-byte create failed: %d %s", recZ.Code, recZ.Body.String())
	}
	resHdr := recZ.Header().Get("X-Cubby-Upload-Result")
	if resHdr == "" {
		t.Fatal("expected X-Cubby-Upload-Result header on 0-byte upload")
	}
	rawJSON, err := base64.StdEncoding.DecodeString(resHdr)
	if err != nil {
		t.Fatalf("invalid base64 result header: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawJSON, &parsed); err != nil || parsed["zero"] != true {
		t.Fatalf("unexpected zero-byte result: %s", rawJSON)
	}

	// 2. Transient OnComplete error cleans up orphan file AND allows retry at previous offset!
	failOnce := true
	svc.OnComplete = func(ctx context.Context, meta *UploadMeta, size int64) (map[string]any, error) {
		if failOnce {
			failOnce = false
			return nil, errors.New("transient hook error")
		}
		return map[string]any{"ok": true}, nil
	}
	reqC := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqC.Header.Set("Upload-Length", "10")
	reqC.Header.Set("Upload-Metadata", "target "+b64("mount")+",mount "+b64("files")+",path "+b64("retry.txt"))
	recC := httptest.NewRecorder()
	svc.HandleCreate(recC, reqC, admin)
	id := strings.TrimPrefix(recC.Header().Get("Location"), "/api/uploads/")

	// Upload first 5 bytes
	reqP1 := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+id, strings.NewReader("hello"))
	reqP1.Header.Set("Content-Type", "application/offset+octet-stream")
	reqP1.Header.Set("Upload-Offset", "0")
	recP1 := httptest.NewRecorder()
	svc.HandlePatch(recP1, reqP1, id)
	if recP1.Code != http.StatusNoContent {
		t.Fatalf("chunk 1 failed: %d", recP1.Code)
	}

	// Upload final 5 bytes -> OnComplete fails!
	reqP2 := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+id, strings.NewReader("world"))
	reqP2.Header.Set("Content-Type", "application/offset+octet-stream")
	reqP2.Header.Set("Upload-Offset", "5")
	recP2 := httptest.NewRecorder()
	svc.HandlePatch(recP2, reqP2, id)
	if recP2.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when OnComplete fails, got %d", recP2.Code)
	}
	// Destination file MUST have been removed (no orphan!)
	if _, err := os.Stat(filepath.Join(mountDir, "retry.txt")); !os.IsNotExist(err) {
		t.Fatal("orphan file was left behind after OnComplete error")
	}
	// HEAD must still report Upload-Offset: 5 so client can retry!
	reqH := httptest.NewRequest(http.MethodHead, "/api/uploads/"+id, nil)
	recH := httptest.NewRecorder()
	svc.HandleHead(recH, reqH, id)
	if recH.Code != http.StatusOK || recH.Header().Get("Upload-Offset") != "5" {
		t.Fatalf("expected HEAD offset 5 after failed finalize, got %d offset=%q", recH.Code, recH.Header().Get("Upload-Offset"))
	}
	// Retry final 5 bytes -> succeeds!
	reqP2Retry := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+id, strings.NewReader("world"))
	reqP2Retry.Header.Set("Content-Type", "application/offset+octet-stream")
	reqP2Retry.Header.Set("Upload-Offset", "5")
	recP2Retry := httptest.NewRecorder()
	svc.HandlePatch(recP2Retry, reqP2Retry, id)
	if recP2Retry.Code != http.StatusNoContent || recP2Retry.Header().Get("Upload-Offset") != "10" {
		t.Fatalf("retry patch failed: %d offset=%s body=%s", recP2Retry.Code, recP2Retry.Header().Get("Upload-Offset"), recP2Retry.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(mountDir, "retry.txt"))
	if err != nil || string(got) != "helloworld" {
		t.Fatalf("retried file mismatch: %q %v", got, err)
	}

	// 3. Dropzone quota re-checked in finalize() AND orphan cleanup on dropzone OnComplete error!
	now := time.Now().Unix()
	_, err = db.WriteExec(ctx, `
		INSERT INTO shares(id, kind, mount_id, path, max_total_size, total_uploaded, minimal, revoked, created_at)
		VALUES('drop-q', 'dropzone', 'files', 'drops', 50, 0, 1, 0, ?)
	`, now)
	if err != nil {
		t.Fatal(err)
	}
	anon := access.Principal{IsAnonymous: true}

	// First test dropzone orphan cleanup when OnComplete fails
	svc.OnComplete = func(ctx context.Context, meta *UploadMeta, size int64) (map[string]any, error) {
		return nil, errors.New("dropzone db error")
	}
	reqD0 := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqD0.Header.Set("Upload-Length", "10")
	reqD0.Header.Set("Upload-Metadata", "target "+b64("dropzone")+",token "+b64("drop-q")+",filename "+b64("orphan.txt"))
	recD0 := httptest.NewRecorder()
	svc.HandleCreate(recD0, reqD0, anon)
	d0ID := strings.TrimPrefix(recD0.Header().Get("Location"), "/api/uploads/")
	reqD0P := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+d0ID, strings.NewReader("0123456789"))
	reqD0P.Header.Set("Content-Type", "application/offset+octet-stream")
	reqD0P.Header.Set("Upload-Offset", "0")
	recD0P := httptest.NewRecorder()
	svc.HandlePatch(recD0P, reqD0P, d0ID)
	if recD0P.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on dropzone OnComplete error, got %d", recD0P.Code)
	}
	dropEntries, _ := os.ReadDir(filepath.Join(mountDir, "drops"))
	if len(dropEntries) != 0 {
		t.Fatalf("expected 0 orphan files in drops dir, found %d", len(dropEntries))
	}

	// Now create upload of 20 bytes while total_uploaded is 0 (passes HandleCreate),
	// then advance total_uploaded to 40 before PATCH so finalize() catches 40+20 > 50!
	svc.OnComplete = nil
	reqD1 := httptest.NewRequest(http.MethodPost, "/api/uploads", nil)
	reqD1.Header.Set("Upload-Length", "20")
	reqD1.Header.Set("Upload-Metadata", "target "+b64("dropzone")+",token "+b64("drop-q")+",filename "+b64("over.txt"))
	recD1 := httptest.NewRecorder()
	svc.HandleCreate(recD1, reqD1, anon)
	if recD1.Code != http.StatusCreated {
		t.Fatalf("expected 201 for dropzone create, got %d", recD1.Code)
	}
	d1ID := strings.TrimPrefix(recD1.Header().Get("Location"), "/api/uploads/")
	_, _ = db.WriteExec(ctx, `UPDATE shares SET total_uploaded = 40 WHERE id = 'drop-q'`)

	reqD1P := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+d1ID, strings.NewReader(strings.Repeat("x", 20)))
	reqD1P.Header.Set("Content-Type", "application/offset+octet-stream")
	reqD1P.Header.Set("Upload-Offset", "0")
	recD1P := httptest.NewRecorder()
	svc.HandlePatch(recD1P, reqD1P, d1ID)
	if recD1P.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on dropzone finalize quota exceeded, got %d: %s", recD1P.Code, recD1P.Body.String())
	}

	// 4. uniqueDropName never exceeds 255 bytes and stays valid UTF-8
	longASCII := strings.Repeat("a", 251) + ".txt"
	longUTF8 := strings.Repeat("测", 83) + ".txt"
	longExt := "." + strings.Repeat("z", 254)
	for _, fn := range []string{longASCII, longUTF8, longExt} {
		out := uniqueDropName(fn)
		if len(out) > 255 {
			t.Fatalf("uniqueDropName(%d bytes) exceeded 255 bytes: len=%d", len(fn), len(out))
		}
		if !utf8.ValidString(out) {
			t.Fatalf("uniqueDropName produced invalid UTF-8: %q", out)
		}
		if _, err := vfs.CleanRel(out); err != nil {
			t.Fatalf("uniqueDropName output failed CleanRel: %q err=%v", out, err)
		}
	}
}
