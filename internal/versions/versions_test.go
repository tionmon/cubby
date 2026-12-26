package versions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

type testEnv struct {
	mountDir string
	roDir    string
	db       *store.DB
	guard    *access.Guard
	svc      *Service
	adminP   access.Principal
	aliceP   access.Principal
	readerP  access.Principal
	anonP    access.Principal
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "files")
	roDir := filepath.Join(dir, "rofiles")
	_ = os.MkdirAll(mountDir, 0o755)
	_ = os.MkdirAll(roDir, 0o755)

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

	admin, _ := db.CreateUser(ctx, "admin", "h", "admin", "")
	alice, _ := db.CreateUser(ctx, "alice", "h", "user", "")
	reader, _ := db.CreateUser(ctx, "reader", "h", "user", "")

	aliceID := alice.ID
	readerID := reader.ID
	_, _ = db.CreateACL(ctx, &aliceID, "files", "/", uint8(access.PermAll))
	_, _ = db.CreateACL(ctx, &aliceID, "files", "/secret", 0)
	_, _ = db.CreateACL(ctx, &readerID, "files", "/", uint8(access.PermRead))
	_, _ = db.CreateACL(ctx, &aliceID, "ro", "/", uint8(access.PermAll))

	return &testEnv{
		mountDir: mountDir,
		roDir:    roDir,
		db:       db,
		guard:    g,
		svc:      New(db, g),
		adminP:   access.Principal{UserID: admin.ID, Username: "admin", Role: "admin"},
		aliceP:   access.Principal{UserID: alice.ID, Username: "alice", Role: "user"},
		readerP:  access.Principal{UserID: reader.ID, Username: "reader", Role: "user"},
		anonP:    access.Principal{IsAnonymous: true},
	}
}

func TestSnapshotFileDedupeRetentionAndFilters(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Binary / non-UTF8 / NUL / oversized MUST be skipped silently
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "notes.txt", []byte("has\x00nul")); err != nil {
		t.Fatalf("NUL snapshot should skip cleanly, got err=%v", err)
	}
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "notes.txt", []byte{0xff, 0xfe, 0xfd}); err != nil {
		t.Fatalf("invalid UTF-8 snapshot should skip cleanly, got err=%v", err)
	}
	big := bytes.Repeat([]byte("a"), MaxSnapshotSize+1)
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "notes.txt", big); err != nil {
		t.Fatalf("oversized snapshot should skip cleanly, got err=%v", err)
	}

	list, err := env.svc.ListFileVersions(ctx, env.aliceP, "files", "notes.txt")
	if err != nil || len(list) != 0 {
		t.Fatalf("expected 0 versions after skipped inputs, got %d err=%v", len(list), err)
	}

	// Snapshot v1 twice (deduped) using equivalent uncleaned path
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "/docs//notes.txt", []byte("version 1")); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "docs/notes.txt", []byte("version 1")); err != nil {
		t.Fatal(err)
	}
	list, err = env.svc.ListFileVersions(ctx, env.aliceP, "files", "docs/notes.txt")
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 deduped version, got %d err=%v", len(list), err)
	}
	if list[0].UserID != env.aliceP.UserID || list[0].Size != 9 || list[0].Path != "docs/notes.txt" {
		t.Fatalf("unexpected meta: %+v", list[0])
	}

	// Snapshot v2 then back to v1 -> 3 versions total
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "docs/notes.txt", []byte("version 2")); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "docs/notes.txt", []byte("version 1")); err != nil {
		t.Fatal(err)
	}
	list, err = env.svc.ListFileVersions(ctx, env.aliceP, "files", "docs/notes.txt")
	if err != nil || len(list) != 3 {
		t.Fatalf("expected 3 versions (v1->v2->v1), got %d err=%v", len(list), err)
	}

	// Snapshot another file to ensure pruning is scoped per (mount_id, path)
	if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "other.txt", []byte("keep me")); err != nil {
		t.Fatal(err)
	}

	// Insert 25 distinct versions -> capped at MaxVersionsPerItem (20)
	for i := 1; i <= 25; i++ {
		if err := env.svc.SnapshotFile(ctx, env.aliceP, "files", "docs/notes.txt", []byte(fmt.Sprintf("rev-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	list, err = env.svc.ListFileVersions(ctx, env.aliceP, "files", "docs/notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != MaxVersionsPerItem {
		t.Fatalf("expected %d retained versions, got %d", MaxVersionsPerItem, len(list))
	}
	newest, err := env.svc.GetFileVersion(ctx, env.aliceP, list[0].ID)
	if err != nil || newest.Content != "rev-25" {
		t.Fatalf("expected newest content rev-25, got %+v err=%v", newest, err)
	}
	oldest, err := env.svc.GetFileVersion(ctx, env.aliceP, list[len(list)-1].ID)
	if err != nil || oldest.Content != "rev-6" {
		t.Fatalf("expected oldest retained content rev-6, got %+v err=%v", oldest, err)
	}

	// other.txt must be unaffected by pruning docs/notes.txt
	otherList, err := env.svc.ListFileVersions(ctx, env.aliceP, "files", "other.txt")
	if err != nil || len(otherList) != 1 {
		t.Fatalf("other.txt should still have 1 version, got %d err=%v", len(otherList), err)
	}
}

func TestSnapshotExistingFileRestoreAndACL(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Missing file returns nil without error
	if err := env.svc.SnapshotExistingFile(ctx, env.aliceP, "files", "missing.txt"); err != nil {
		t.Fatalf("SnapshotExistingFile on missing file should return nil, got %v", err)
	}

	// Create real file and snapshot it before overwriting
	fp := filepath.Join(env.mountDir, "readme.md")
	_ = os.WriteFile(fp, []byte("# Initial"), 0o644)
	if err := env.svc.SnapshotExistingFile(ctx, env.aliceP, "files", "readme.md"); err != nil {
		t.Fatal(err)
	}
	// Overwrite on disk with unsaved newer edit
	_ = os.WriteFile(fp, []byte("# Edited v2"), 0o644)

	list, err := env.svc.ListFileVersions(ctx, env.aliceP, "files", "readme.md")
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 initial snapshot, got %d err=%v", len(list), err)
	}
	v1ID := list[0].ID

	// Reader can list and read version, but CANNOT restore
	if _, err := env.svc.GetFileVersion(ctx, env.readerP, v1ID); err != nil {
		t.Fatalf("reader should be able to GetFileVersion: %v", err)
	}
	if _, err := env.svc.RestoreFileVersion(ctx, env.readerP, v1ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("reader RestoreFileVersion expected ErrForbidden, got %v", err)
	}
	if _, err := env.svc.GetFileVersion(ctx, env.anonP, v1ID); !errors.Is(err, access.ErrUnauthenticated) {
		t.Fatalf("anon GetFileVersion expected ErrUnauthenticated, got %v", err)
	}

	// Alice restores v1 -> MUST snapshot "# Edited v2" first, then write "# Initial" to disk!
	restored, err := env.svc.RestoreFileVersion(ctx, env.aliceP, v1ID)
	if err != nil {
		t.Fatalf("RestoreFileVersion failed: %v", err)
	}
	if restored.Content != "# Initial" {
		t.Fatalf("expected restored content '# Initial', got %q", restored.Content)
	}
	onDisk, err := os.ReadFile(fp)
	if err != nil || string(onDisk) != "# Initial" {
		t.Fatalf("disk content mismatch after restore: %q err=%v", onDisk, err)
	}

	// Verify pre-restore "# Edited v2" was snapshotted so restore is undoable!
	listAfter, err := env.svc.ListFileVersions(ctx, env.aliceP, "files", "readme.md")
	if err != nil || len(listAfter) != 2 {
		t.Fatalf("expected 2 versions after undoable restore, got %d err=%v", len(listAfter), err)
	}
	latestSnap, err := env.svc.GetFileVersion(ctx, env.aliceP, listAfter[0].ID)
	if err != nil || latestSnap.Content != "# Edited v2" {
		t.Fatalf("expected pre-restore snapshot '# Edited v2', got %+v err=%v", latestSnap, err)
	}

	// Denied subtree ACL enforced on GetFileVersion and ListFileVersions
	_ = os.MkdirAll(filepath.Join(env.mountDir, "secret"), 0o755)
	_ = os.WriteFile(filepath.Join(env.mountDir, "secret", "key.txt"), []byte("topsecret"), 0o644)
	if err := env.svc.SnapshotExistingFile(ctx, env.adminP, "files", "secret/key.txt"); err != nil {
		t.Fatal(err)
	}
	secList, err := env.svc.ListFileVersions(ctx, env.adminP, "files", "secret/key.txt")
	if err != nil || len(secList) != 1 {
		t.Fatalf("admin should see secret version: %d %v", len(secList), err)
	}
	if _, err := env.svc.ListFileVersions(ctx, env.aliceP, "files", "secret/key.txt"); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("alice ListFileVersions on /secret expected ErrForbidden, got %v", err)
	}
	if _, err := env.svc.GetFileVersion(ctx, env.aliceP, secList[0].ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("alice GetFileVersion on /secret expected ErrForbidden, got %v", err)
	}

	// Read-only mount rejects RestoreFileVersion with ErrReadOnly
	_ = os.WriteFile(filepath.Join(env.roDir, "doc.txt"), []byte("ro text"), 0o644)
	if err := env.svc.SnapshotExistingFile(ctx, env.aliceP, "ro", "doc.txt"); err != nil {
		t.Fatal(err)
	}
	roVers, err := env.svc.ListFileVersions(ctx, env.aliceP, "ro", "doc.txt")
	if err != nil || len(roVers) != 1 {
		t.Fatalf("expected 1 ro version, got %d %v", len(roVers), err)
	}
	if _, err := env.svc.RestoreFileVersion(ctx, env.aliceP, roVers[0].ID); !errors.Is(err, access.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly restoring to ro mount, got %v", err)
	}

	// Nonexistent version returns ErrNotFound
	if _, err := env.svc.GetFileVersion(ctx, env.adminP, 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestMemoVersionsDedupeRetentionAndCascade(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	now := time.Now().Unix()
	res1, err := env.db.WriteExec(ctx, `
		INSERT INTO memos(uid, creator_id, content, visibility, pinned, archived, created_at, updated_at)
		VALUES('uid1', ?, 'initial', 'private', 0, 0, ?, ?)
	`, env.aliceP.UserID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	memo1, _ := res1.LastInsertId()

	res2, err := env.db.WriteExec(ctx, `
		INSERT INTO memos(uid, creator_id, content, visibility, pinned, archived, created_at, updated_at)
		VALUES('uid2', ?, 'memo2', 'private', 0, 0, ?, ?)
	`, env.aliceP.UserID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	memo2, _ := res2.LastInsertId()

	// Dedup identical consecutive content
	if err := env.svc.SnapshotMemo(ctx, memo1, "first"); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.SnapshotMemo(ctx, memo1, "first"); err != nil {
		t.Fatal(err)
	}
	mvList, err := env.svc.ListMemoVersions(ctx, memo1)
	if err != nil || len(mvList) != 1 {
		t.Fatalf("expected 1 deduped memo version, got %d err=%v", len(mvList), err)
	}

	// Snapshot memo2 and verify GetMemoVersion isolates memoID
	if err := env.svc.SnapshotMemo(ctx, memo2, "other memo"); err != nil {
		t.Fatal(err)
	}
	m2List, err := env.svc.ListMemoVersions(ctx, memo2)
	if err != nil || len(m2List) != 1 {
		t.Fatal(err)
	}
	if _, err := env.svc.GetMemoVersion(ctx, memo1, m2List[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-memo version lookup, got %v", err)
	}
	gotM2, err := env.svc.GetMemoVersion(ctx, memo2, m2List[0].ID)
	if err != nil || gotM2.Content != "other memo" {
		t.Fatalf("GetMemoVersion mismatch: %+v err=%v", gotM2, err)
	}

	// Insert 25 distinct versions for memo1 -> retain latest 20
	for i := 1; i <= 25; i++ {
		if err := env.svc.SnapshotMemo(ctx, memo1, fmt.Sprintf("memo-rev-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	mvList, err = env.svc.ListMemoVersions(ctx, memo1)
	if err != nil || len(mvList) != MaxVersionsPerItem {
		t.Fatalf("expected %d retained memo versions, got %d err=%v", MaxVersionsPerItem, len(mvList), err)
	}
	if mvList[0].Content != "memo-rev-25" || mvList[len(mvList)-1].Content != "memo-rev-6" {
		t.Fatalf("unexpected memo retention window: newest=%q oldest=%q", mvList[0].Content, mvList[len(mvList)-1].Content)
	}

	// Deleting memo1 cascades delete to memo_versions while keeping memo2 versions
	if _, err := env.db.WriteExec(ctx, "DELETE FROM memos WHERE id = ?", memo1); err != nil {
		t.Fatal(err)
	}
	mvList, err = env.svc.ListMemoVersions(ctx, memo1)
	if err != nil || len(mvList) != 0 {
		t.Fatalf("expected 0 versions after memo cascade delete, got %d err=%v", len(mvList), err)
	}
	m2List, _ = env.svc.ListMemoVersions(ctx, memo2)
	if len(m2List) != 1 {
		t.Fatalf("memo2 versions should remain intact, got %d", len(m2List))
	}
}

func TestConcurrentSnapshotRaceSafe(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = env.svc.SnapshotFile(ctx, env.aliceP, "files", "concurrent.txt", []byte(fmt.Sprintf("body-%d", n)))
		}(i)
	}
	wg.Wait()

	list, err := env.svc.ListFileVersions(ctx, env.aliceP, "files", "concurrent.txt")
	if err != nil || len(list) == 0 || len(list) > MaxVersionsPerItem {
		t.Fatalf("unexpected concurrent versions count: %d err=%v", len(list), err)
	}
}
