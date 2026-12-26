package fileindex

import (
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
	mount1 string
	mount2 string
	db     *store.DB
	guard  *access.Guard
	svc    *Service
	adminP access.Principal
	bobP   access.Principal
	anonP  access.Principal
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	mount1 := filepath.Join(dir, "m1")
	mount2 := filepath.Join(dir, "m2")
	_ = os.MkdirAll(mount1, 0o755)
	_ = os.MkdirAll(mount2, 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	cfg.QuickMounts = []config.MountSpec{
		{
			ID: "m1", Name: "Mount 1", Driver: "local", Source: "cli",
			Config: map[string]string{"path": mount1},
		},
		{
			ID: "m2", Name: "Mount 2", Driver: "local", ReadOnly: true, Source: "cli",
			Config: map[string]string{"path": mount2},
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
	bob, _ := db.CreateUser(ctx, "bob", "h", "user", "")
	bobID := bob.ID

	// Anonymous can only read /public on m1
	_, _ = db.CreateACL(ctx, nil, "m1", "/public", uint8(access.PermRead))
	// Bob can read all of m1 EXCEPT /secret (explicit deny 0), and cannot access m2 at all
	_, _ = db.CreateACL(ctx, &bobID, "m1", "/", uint8(access.PermAll))
	_, _ = db.CreateACL(ctx, &bobID, "m1", "/secret", 0)

	return &testEnv{
		mount1: mount1,
		mount2: mount2,
		db:     db,
		guard:  g,
		svc:    New(db, g),
		adminP: access.Principal{UserID: admin.ID, Username: "admin", Role: "admin"},
		bobP:   access.Principal{UserID: bob.ID, Username: "bob", Role: "user"},
		anonP:  access.Principal{IsAnonymous: true},
	}
}

func TestReindexSearchACLAndStalePruning(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	_ = os.MkdirAll(filepath.Join(env.mount1, "public"), 0o755)
	_ = os.MkdirAll(filepath.Join(env.mount1, "private"), 0o755)
	_ = os.MkdirAll(filepath.Join(env.mount1, "secret"), 0o755)
	_ = os.WriteFile(filepath.Join(env.mount1, "public", "quarterly_report.pdf"), []byte("pub"), 0o644)
	_ = os.WriteFile(filepath.Join(env.mount1, "public", "文档说明.md"), []byte("zh"), 0o644)
	_ = os.WriteFile(filepath.Join(env.mount1, "private", "quarterly_report_priv.pdf"), []byte("priv"), 0o644)
	_ = os.WriteFile(filepath.Join(env.mount1, "secret", "quarterly_report_secret.pdf"), []byte("sec"), 0o644)
	_ = os.WriteFile(filepath.Join(env.mount2, "quarterly_report_m2.pdf"), []byte("m2"), 0o644)
	_ = os.WriteFile(filepath.Join(env.mount1, "public", "go.mod"), []byte("module test"), 0o644)

	// Cyclic symlinked dir inside m1 MUST be skipped safely
	_ = os.Symlink(env.mount1, filepath.Join(env.mount1, "public", "loop_dir"))

	n, err := env.svc.ReindexAll(ctx)
	if err != nil {
		t.Fatalf("ReindexAll failed: %v", err)
	}
	if n < 8 {
		t.Fatalf("expected at least 8 indexed entries, got %d", n)
	}

	st, err := env.svc.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.TotalEntries != n || st.LastIndexed <= 0 || st.Indexing {
		t.Fatalf("unexpected stats: %+v", st)
	}

	// Admin sees all 4 quarterly_report files across m1 and m2
	adminHits, err := env.svc.Search(ctx, env.adminP, "", "quarterly_report", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(adminHits) != 4 {
		t.Fatalf("admin expected 4 hits, got %d: %+v", len(adminHits), adminHits)
	}

	// Mount filter restricts to m2
	m2Hits, err := env.svc.Search(ctx, env.adminP, "m2", "quarterly_report", 20)
	if err != nil || len(m2Hits) != 1 || m2Hits[0].MountID != "m2" {
		t.Fatalf("m2 filter expected 1 hit, got %+v err=%v", m2Hits, err)
	}

	// Bob sees ONLY public + private on m1 (NEVER /secret, NEVER m2)
	bobHits, err := env.svc.Search(ctx, env.bobP, "", "quarterly_report", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(bobHits) != 2 {
		t.Fatalf("bob expected 2 hits, got %d: %+v", len(bobHits), bobHits)
	}
	for _, h := range bobHits {
		if h.MountID != "m1" || h.Path == "secret/quarterly_report_secret.pdf" {
			t.Fatalf("ACL bypass detected for bob: %+v", h)
		}
	}

	// Anonymous sees ONLY /public on m1
	anonHits, err := env.svc.Search(ctx, env.anonP, "", "quarterly_report", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(anonHits) != 1 || anonHits[0].Path != "public/quarterly_report.pdf" {
		t.Fatalf("anon expected only public hit, got %+v", anonHits)
	}

	// Scoped API token without files:read/mcp gets ZERO hits
	scopedP := access.Principal{UserID: env.bobP.UserID, Username: "bob", Role: "user", Scopes: []string{"memos"}}
	scopedHits, err := env.svc.Search(ctx, scopedP, "", "quarterly_report", 20)
	if err != nil || len(scopedHits) != 0 {
		t.Fatalf("memos-only token expected 0 hits, got %+v err=%v", scopedHits, err)
	}

	// Short token (<=2 runes) LIKE search (ASCII & CJK)
	goHits, err := env.svc.Search(ctx, env.anonP, "m1", "go", 10)
	if err != nil || len(goHits) != 1 || goHits[0].Name != "go.mod" {
		t.Fatalf("short ASCII LIKE search mismatch: %+v err=%v", goHits, err)
	}
	zhShort, err := env.svc.Search(ctx, env.anonP, "m1", "文档", 10)
	if err != nil || len(zhShort) != 1 || zhShort[0].Name != "文档说明.md" {
		t.Fatalf("short CJK LIKE search mismatch: %+v err=%v", zhShort, err)
	}
	zhFTS, err := env.svc.Search(ctx, env.anonP, "m1", "文档说明", 10)
	if err != nil || len(zhFTS) != 1 || zhFTS[0].Name != "文档说明.md" {
		t.Fatalf("CJK FTS5 search mismatch: %+v err=%v", zhFTS, err)
	}

	// Mixed FTS5 (>=3 runes) + LIKE (<3 runes) query + NUL/quotes/FTS syntax chars
	mixHits, err := env.svc.Search(ctx, env.anonP, "m1", "go\x00 mod", 10)
	if err != nil || len(mixHits) != 1 || mixHits[0].Name != "go.mod" {
		t.Fatalf("mixed search mismatch: %+v err=%v", mixHits, err)
	}
	if _, err := env.svc.Search(ctx, env.adminP, "", `"unclosed OR NOT * : % _ \`, 10); err != nil {
		t.Fatalf("special chars search must not fail: %v", err)
	}

	// Delete file from disk and immediately reindex (same second!) -> stale row must be pruned!
	if err := os.Remove(filepath.Join(env.mount1, "public", "quarterly_report.pdf")); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.ReindexMount(ctx, "m1"); err != nil {
		t.Fatalf("ReindexMount m1 failed: %v", err)
	}
	anonAfter, err := env.svc.Search(ctx, env.anonP, "m1", "quarterly_report", 10)
	if err != nil || len(anonAfter) != 0 {
		t.Fatalf("expected stale deleted file pruned after same-second reindex, got %+v err=%v", anonAfter, err)
	}

	// Unknown mount returns ErrMountNotFound
	if _, err := env.svc.ReindexMount(ctx, "nonexistent"); !errors.Is(err, access.ErrMountNotFound) {
		t.Fatalf("expected ErrMountNotFound, got %v", err)
	}
}

func TestUpsertAndDeletePathDescendants(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	now := time.Now().Unix()
	_ = env.svc.UpsertPath(ctx, "m1", "a_b", "a_b", true, 0, "", now)
	_ = env.svc.UpsertPath(ctx, "m1", "a_b/one.txt", "one.txt", false, 10, "text/plain", now)
	_ = env.svc.UpsertPath(ctx, "m1", "a_b/sub/two.txt", "two.txt", false, 20, "text/plain", now)
	_ = env.svc.UpsertPath(ctx, "m1", "a_b2/keep.txt", "keep.txt", false, 30, "text/plain", now)
	// Wildcard trap: "axb" matches unescaped LIKE "a_b/%"!
	_ = env.svc.UpsertPath(ctx, "m1", "axb/trap.txt", "trap.txt", false, 40, "text/plain", now)

	// Upsert updates existing row in place and updates FTS
	_ = env.svc.UpsertPath(ctx, "m1", "a_b/one.txt", "renamed_one.txt", false, 99, "text/plain", now+1)
	hits, err := env.svc.Search(ctx, env.adminP, "m1", "renamed_one", 10)
	if err != nil || len(hits) != 1 || hits[0].Size != 99 {
		t.Fatalf("expected updated upsert hit, got %+v err=%v", hits, err)
	}

	// DeletePath("m1", "a_b") removes a_b, a_b/one.txt, a_b/sub/two.txt, but keeps a_b2 and axb!
	if err := env.svc.DeletePath(ctx, "m1", "a_b"); err != nil {
		t.Fatal(err)
	}

	st, err := env.svc.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.TotalEntries != 2 {
		t.Fatalf("expected exactly 2 remaining entries (a_b2/keep.txt and axb/trap.txt), got %d", st.TotalEntries)
	}
	if hits, _ := env.svc.Search(ctx, env.adminP, "m1", "trap", 10); len(hits) != 1 {
		t.Fatalf("axb/trap.txt must NOT be deleted by LIKE wildcard, got %+v", hits)
	}
	if hits, _ := env.svc.Search(ctx, env.adminP, "m1", "keep", 10); len(hits) != 1 {
		t.Fatalf("a_b2/keep.txt must NOT be deleted, got %+v", hits)
	}
}

func TestBatchChunkingAndDepthLimit(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Create 250 files (> upsertBatchSize of 200) to exercise multi-chunk WriteTx batching
	bulkDir := filepath.Join(env.mount1, "public", "bulk")
	_ = os.MkdirAll(bulkDir, 0o755)
	for i := range 250 {
		_ = os.WriteFile(filepath.Join(bulkDir, fmt.Sprintf("item_%03d.txt", i)), []byte("x"), 0o644)
	}

	// Create a 19-level deep directory chain (maxWalkDepth = 16)
	deep := env.mount1
	for d := 1; d <= 19; d++ {
		deep = filepath.Join(deep, fmt.Sprintf("d%02d", d))
	}
	_ = os.MkdirAll(deep, 0o755)
	_ = os.WriteFile(filepath.Join(deep, "too_deep.txt"), []byte("deep"), 0o644)

	n, err := env.svc.ReindexMount(ctx, "m1")
	if err != nil {
		t.Fatalf("ReindexMount failed: %v", err)
	}
	if n < 252 {
		t.Fatalf("expected >= 252 indexed entries, got %d", n)
	}

	// too_deep.txt at depth 20 must NOT be indexed
	deepHits, err := env.svc.Search(ctx, env.adminP, "m1", "too_deep", 10)
	if err != nil || len(deepHits) != 0 {
		t.Fatalf("file beyond maxWalkDepth should not be indexed, got %+v err=%v", deepHits, err)
	}

	// Sample from second batch chunk should be searchable
	h249, err := env.svc.Search(ctx, env.anonP, "m1", "item_249", 10)
	if err != nil || len(h249) != 1 {
		t.Fatalf("expected item_249 from second chunk, got %+v err=%v", h249, err)
	}
}

func TestConcurrentReindexAndStartBackgroundCancel(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	for i := range 30 {
		_ = os.WriteFile(filepath.Join(env.mount1, fmt.Sprintf("c_%02d.txt", i)), []byte("data"), 0o644)
	}

	// Concurrent ReindexAll + Search + UpsertPath under -race
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = env.svc.ReindexAll(ctx)
		}()
	}
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = env.svc.Search(ctx, env.adminP, "", "c_0", 10)
		}()
	}
	wg.Wait()

	// StartBackground cancels cleanly before initial 2s timer fires
	bgCtx, cancel := context.WithCancel(ctx)
	env.svc.StartBackground(bgCtx)
	time.Sleep(20 * time.Millisecond)
	cancel()
}
