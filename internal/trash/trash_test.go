package trash

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

type testEnv struct {
	dir      string
	mountDir string
	roDir    string
	cfg      *config.Config
	db       *store.DB
	guard    *access.Guard
	svc      *Service
	adminP   access.Principal
	aliceP   access.Principal
	bobP     access.Principal
	anonP    access.Principal
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "files")
	roDir := filepath.Join(dir, "rofiles")
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	cfg.QuickMounts = []config.MountSpec{
		{
			ID: "files", Name: "Files", Driver: "local", Source: "cli",
			Config: map[string]string{"path": mountDir},
		},
		{
			ID: "ro", Name: "ReadOnly", Driver: "local", ReadOnly: true, Source: "cli",
			Config: map[string]string{"path": roDir},
		},
	}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	authSvc, err := auth.NewService(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })

	admin, err := db.CreateUser(ctx, "admin", "h", "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := db.CreateUser(ctx, "alice", "h", "user", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.CreateUser(ctx, "bob", "h", "user", "")
	if err != nil {
		t.Fatal(err)
	}

	aliceID := alice.ID
	bobID := bob.ID
	_, _ = db.CreateACL(ctx, &aliceID, "files", "/", uint8(access.PermAll))
	_, _ = db.CreateACL(ctx, &bobID, "files", "/", uint8(access.PermAll))
	_, _ = db.CreateACL(ctx, &aliceID, "ro", "/", uint8(access.PermAll))

	return &testEnv{
		dir:      dir,
		mountDir: mountDir,
		roDir:    roDir,
		cfg:      cfg,
		db:       db,
		guard:    g,
		svc:      New(db, g, 0), // verifies default ttlDays = 30
		adminP:   access.Principal{UserID: admin.ID, Username: "admin", Role: "admin"},
		aliceP:   access.Principal{UserID: alice.ID, Username: "alice", Role: "user"},
		bobP:     access.Principal{UserID: bob.ID, Username: "bob", Role: "user"},
		anonP:    access.Principal{IsAnonymous: true},
	}
}

func TestMoveToTrashListAndRestoreFile(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	if err := os.MkdirAll(filepath.Join(env.mountDir, "docs", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(env.mountDir, "docs", "sub", "report.txt")
	if err := os.WriteFile(filePath, []byte("hello cubby trash"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Reject anonymous & root path
	if _, err := env.svc.MoveToTrash(ctx, env.anonP, "files", "docs/sub/report.txt"); !errors.Is(err, access.ErrUnauthenticated) {
		t.Fatalf("expected ErrUnauthenticated, got %v", err)
	}
	if _, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", ""); !errors.Is(err, vfs.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for root, got %v", err)
	}
	if _, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "/"); !errors.Is(err, vfs.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for /, got %v", err)
	}

	// Read-only mount must fail
	_ = os.WriteFile(filepath.Join(env.roDir, "frozen.txt"), []byte("nope"), 0o644)
	if _, err := env.svc.MoveToTrash(ctx, env.aliceP, "ro", "frozen.txt"); !errors.Is(err, access.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly, got %v", err)
	}

	// Move file to trash
	item, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "docs/sub/report.txt")
	if err != nil {
		t.Fatalf("MoveToTrash failed: %v", err)
	}
	if item.ID <= 0 || item.UserID != env.aliceP.UserID || item.MountID != "files" || item.OrigPath != "docs/sub/report.txt" {
		t.Fatalf("unexpected TrashItem: %+v", item)
	}
	if item.Name != "report.txt" || item.IsDir || item.Size != int64(len("hello cubby trash")) {
		t.Fatalf("unexpected file metadata: %+v", item)
	}
	if item.ExpiresAt-item.DeletedAt != DefaultTTLDays*86400 {
		t.Fatalf("expected default 30d TTL, got delta %d", item.ExpiresAt-item.DeletedAt)
	}

	// Original file must be gone
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		t.Fatalf("expected original file deleted, stat err=%v", err)
	}

	// Managed trash copy must exist
	trashEntries, err := os.ReadDir(filepath.Join(env.cfg.StoreDir(), "trash"))
	if err != nil || len(trashEntries) != 1 {
		t.Fatalf("expected 1 managed trash file, got %d (err=%v)", len(trashEntries), err)
	}

	// Ownership: Alice sees it, Admin sees it, Bob does not
	aliceItems, total, hasMore, err := env.svc.List(ctx, env.aliceP, 10, 0)
	if err != nil || total != 1 || hasMore || len(aliceItems) != 1 {
		t.Fatalf("alice List mismatch: len=%d total=%d hasMore=%v err=%v", len(aliceItems), total, hasMore, err)
	}
	bobItems, bobTotal, _, err := env.svc.List(ctx, env.bobP, 10, 0)
	if err != nil || bobTotal != 0 || len(bobItems) != 0 {
		t.Fatalf("bob should not see alice's trash: len=%d total=%d err=%v", len(bobItems), bobTotal, err)
	}
	adminItems, adminTotal, _, err := env.svc.List(ctx, env.adminP, 10, 0)
	if err != nil || adminTotal != 1 || len(adminItems) != 1 {
		t.Fatalf("admin should see all trash: len=%d total=%d err=%v", len(adminItems), adminTotal, err)
	}

	// Bob cannot restore or delete Alice's trash item
	if _, _, err := env.svc.Restore(ctx, env.bobP, item.ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("bob Restore expected ErrForbidden, got %v", err)
	}
	if err := env.svc.DeletePermanent(ctx, env.bobP, item.ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("bob DeletePermanent expected ErrForbidden, got %v", err)
	}

	// Remove parent directory docs/sub completely before Restore to test parent dir recreation
	if err := os.RemoveAll(filepath.Join(env.mountDir, "docs")); err != nil {
		t.Fatal(err)
	}

	mountID, restoredPath, err := env.svc.Restore(ctx, env.aliceP, item.ID)
	if err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if mountID != "files" || restoredPath != "docs/sub/report.txt" {
		t.Fatalf("unexpected restore target: mount=%q path=%q", mountID, restoredPath)
	}
	got, err := os.ReadFile(filePath)
	if err != nil || string(got) != "hello cubby trash" {
		t.Fatalf("restored content mismatch: %q err=%v", got, err)
	}

	// Trash DB row and managed file must be gone after Restore
	aliceItems, total, _, err = env.svc.List(ctx, env.aliceP, 10, 0)
	if err != nil || total != 0 || len(aliceItems) != 0 {
		t.Fatalf("expected empty trash after restore, got total=%d", total)
	}
	trashEntries, _ = os.ReadDir(filepath.Join(env.cfg.StoreDir(), "trash"))
	if len(trashEntries) != 0 {
		t.Fatalf("expected managed trash cleaned up, remaining=%d", len(trashEntries))
	}
}

func TestRestoreCollisionNaming(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Trash report.txt twice with a conflicting file kept in place
	p := filepath.Join(env.mountDir, "report.txt")
	_ = os.WriteFile(p, []byte("v1"), 0o644)
	it1, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "report.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(p, []byte("v2"), 0o644)
	it2, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "report.txt")
	if err != nil {
		t.Fatal(err)
	}
	// Keep a fresh report.txt at original location
	_ = os.WriteFile(p, []byte("current"), 0o644)

	_, r1, err := env.svc.Restore(ctx, env.aliceP, it1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r1 != "report (restored).txt" {
		t.Fatalf("first collision expected 'report (restored).txt', got %q", r1)
	}
	_, r2, err := env.svc.Restore(ctx, env.aliceP, it2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r2 != "report (restored 2).txt" {
		t.Fatalf("second collision expected 'report (restored 2).txt', got %q", r2)
	}

	// Verify dotfile collision (.env -> .env (restored))
	envPath := filepath.Join(env.mountDir, ".env")
	_ = os.WriteFile(envPath, []byte("A=1"), 0o644)
	itEnv, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", ".env")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(envPath, []byte("A=2"), 0o644)
	_, rEnv, err := env.svc.Restore(ctx, env.aliceP, itEnv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rEnv != ".env (restored)" {
		t.Fatalf("dotfile collision expected '.env (restored)', got %q", rEnv)
	}

	// Verify directory with dot in name collision (v1.0 -> v1.0 (restored))
	dirPath := filepath.Join(env.mountDir, "v1.0")
	_ = os.MkdirAll(dirPath, 0o755)
	_ = os.WriteFile(filepath.Join(dirPath, "a.txt"), []byte("old"), 0o644)
	itDir, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "v1.0")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(dirPath, 0o755)
	_, rDir, err := env.svc.Restore(ctx, env.aliceP, itDir.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rDir != "v1.0 (restored)" {
		t.Fatalf("dir collision expected 'v1.0 (restored)', got %q", rDir)
	}
	if b, err := os.ReadFile(filepath.Join(env.mountDir, rDir, "a.txt")); err != nil || string(b) != "old" {
		t.Fatalf("restored dir content mismatch: %q %v", b, err)
	}
}

func TestMoveToTrashDirectorySizeAndSymlinkSkip(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	proj := filepath.Join(env.mountDir, "project")
	_ = os.MkdirAll(filepath.Join(proj, "nested", "empty"), 0o755)
	_ = os.WriteFile(filepath.Join(proj, "a.txt"), []byte("12345"), 0o644)
	_ = os.WriteFile(filepath.Join(proj, "nested", "b.txt"), []byte("1234567890"), 0o644)
	// Cyclic symlinked directory must be skipped safely!
	_ = os.Symlink(proj, filepath.Join(proj, "loop"))

	item, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "project")
	if err != nil {
		t.Fatalf("MoveToTrash dir failed: %v", err)
	}
	if !item.IsDir {
		t.Fatal("expected IsDir=true")
	}
	if item.Size != 15 {
		t.Fatalf("expected recursive dir size=15, got %d", item.Size)
	}
	if _, err := os.Stat(proj); !os.IsNotExist(err) {
		t.Fatalf("expected original dir removed, err=%v", err)
	}

	_, restored, err := env.svc.Restore(ctx, env.aliceP, item.ID)
	if err != nil {
		t.Fatalf("Restore dir failed: %v", err)
	}
	if restored != "project" {
		t.Fatalf("expected restored='project', got %q", restored)
	}
	b1, err := os.ReadFile(filepath.Join(proj, "a.txt"))
	if err != nil || string(b1) != "12345" {
		t.Fatalf("restored a.txt mismatch: %q %v", b1, err)
	}
	b2, err := os.ReadFile(filepath.Join(proj, "nested", "b.txt"))
	if err != nil || string(b2) != "1234567890" {
		t.Fatalf("restored b.txt mismatch: %q %v", b2, err)
	}
	if st, err := os.Stat(filepath.Join(proj, "nested", "empty")); err != nil || !st.IsDir() {
		t.Fatalf("expected empty subdir restored: %v", err)
	}
}

func TestMoveToTrashRollbackWhenRemoveFails(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Deny alice on /protected/locked so recursive h.Remove("protected", true) fails with ErrForbidden!
	aliceID := env.aliceP.UserID
	_, _ = env.db.CreateACL(ctx, &aliceID, "files", "/protected/locked", 0)

	_ = os.MkdirAll(filepath.Join(env.mountDir, "protected", "locked"), 0o755)
	_ = os.WriteFile(filepath.Join(env.mountDir, "protected", "ok.txt"), []byte("ok"), 0o644)
	_ = os.WriteFile(filepath.Join(env.mountDir, "protected", "locked", "secret.txt"), []byte("no"), 0o644)

	_, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "protected")
	if !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on denied subtree remove, got %v", err)
	}

	// Verify rollback left ZERO DB rows and ZERO managed trash files!
	_, total, _, err := env.svc.List(ctx, env.adminP, 50, 0)
	if err != nil || total != 0 {
		t.Fatalf("expected 0 trash rows after rollback, got total=%d err=%v", total, err)
	}
	entries, _ := os.ReadDir(filepath.Join(env.cfg.StoreDir(), "trash"))
	if len(entries) != 0 {
		t.Fatalf("expected 0 managed trash files after rollback, got %d", len(entries))
	}
}

func TestDeletePermanentEmptyPruneAndPagination(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Create 3 items for alice and 2 for bob
	for _, f := range []string{"a1.txt", "a2.txt", "a3.txt"} {
		_ = os.WriteFile(filepath.Join(env.mountDir, f), []byte(f), 0o644)
		if _, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", f); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"b1.txt", "b2.txt"} {
		_ = os.WriteFile(filepath.Join(env.mountDir, f), []byte(f), 0o644)
		if _, err := env.svc.MoveToTrash(ctx, env.bobP, "files", f); err != nil {
			t.Fatal(err)
		}
	}

	// Pagination for alice (limit 2, offset 0 -> hasMore=true; offset 2 -> hasMore=false)
	p1, total, hasMore, err := env.svc.List(ctx, env.aliceP, 2, 0)
	if err != nil || total != 3 || !hasMore || len(p1) != 2 {
		t.Fatalf("page 1 mismatch: len=%d total=%d hasMore=%v err=%v", len(p1), total, hasMore, err)
	}
	if p1[0].Name != "a3.txt" || p1[1].Name != "a2.txt" {
		t.Fatalf("expected DESC order [a3, a2], got [%s, %s]", p1[0].Name, p1[1].Name)
	}
	p2, total, hasMore, err := env.svc.List(ctx, env.aliceP, 2, 2)
	if err != nil || total != 3 || hasMore || len(p2) != 1 || p2[0].Name != "a1.txt" {
		t.Fatalf("page 2 mismatch: %+v total=%d hasMore=%v err=%v", p2, total, hasMore, err)
	}

	// DeletePermanent one of alice's items
	if err := env.svc.DeletePermanent(ctx, env.aliceP, p1[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.DeletePermanent(ctx, env.aliceP, p1[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second delete, got %v", err)
	}

	// Expire one of bob's items and run PruneExpired
	bobList, _, _, _ := env.svc.List(ctx, env.bobP, 10, 0)
	if len(bobList) != 2 {
		t.Fatalf("expected 2 bob items, got %d", len(bobList))
	}
	_, err = env.db.WriteExec(ctx, "UPDATE trash_items SET expires_at = ? WHERE id = ?", time.Now().Unix()-10, bobList[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	pruned, err := env.svc.PruneExpired(ctx)
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned expired item, got %d err=%v", pruned, err)
	}

	// Alice Empty only clears Alice's remaining 2 items, leaving Bob's 1 item intact
	emptied, err := env.svc.Empty(ctx, env.aliceP)
	if err != nil || emptied != 2 {
		t.Fatalf("expected alice Empty=2, got %d err=%v", emptied, err)
	}
	_, bobRem, _, _ := env.svc.List(ctx, env.bobP, 10, 0)
	if bobRem != 1 {
		t.Fatalf("expected bob still has 1 item, got %d", bobRem)
	}

	// Admin Empty clears remaining items
	adminEmptied, err := env.svc.Empty(ctx, env.adminP)
	if err != nil || adminEmptied != 1 {
		t.Fatalf("expected admin Empty=1, got %d err=%v", adminEmptied, err)
	}
	trashEntries, _ := os.ReadDir(filepath.Join(env.cfg.StoreDir(), "trash"))
	if len(trashEntries) != 0 {
		t.Fatalf("expected 0 managed trash files left, got %d", len(trashEntries))
	}
}

func TestConcurrentRestoreRaceSafe(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	_ = os.WriteFile(filepath.Join(env.mountDir, "race.txt"), []byte("concurrent"), 0o644)
	it, err := env.svc.MoveToTrash(ctx, env.aliceP, "files", "race.txt")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := env.svc.Restore(ctx, env.aliceP, it.ID); err == nil {
				mu.Lock()
				successes++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if successes != 1 {
		t.Fatalf("expected exactly 1 concurrent restore success, got %d", successes)
	}
}
