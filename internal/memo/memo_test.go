package memo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
)

func TestExtractTagsSkipsCodeAndURLs(t *testing.T) {
	md := "# Heading Not Tag\n今天看完了 #读书 和 #工作/2026，详见 https://example.com/doc#notatag\n`#inline_skip` 应该跳过。\n```go\n// #fenced_skip\n```\n最后再来一个 #Cubby-Note 和重复的 #读书"
	got := ExtractTags(md)
	want := []string{"读书", "工作/2026", "Cubby-Note"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractTags = %#v, want %#v", got, want)
	}
}

func TestMemoFTS5ShortLikeAndInjectionSafety(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	u1, _ := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "alice", "password123")
	u2, _ := db.CreateUser(ctx, "bob", "hash", "user", "")
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	svc := New(db, g)
	alice := access.Principal{UserID: u1.ID, Username: u1.Username, Role: u1.Role}
	bob := access.Principal{UserID: u2.ID, Username: u2.Username, Role: u2.Role}
	anon := access.Principal{IsAnonymous: true}

	m1, err := svc.Create(ctx, alice, CreateReq{
		Content:    "研究文件快递柜与局域网空投架构 #读书 #架构",
		Visibility: "private",
		Attachments: []Attachment{{
			MountID: "home", Path: "spec.pdf", Name: "spec.pdf", Size: 1024, Mime: "application/pdf",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(m1.Tags) != 2 || len(m1.Attachments) != 1 {
		t.Fatalf("expected 2 tags and 1 attachment: %+v", m1)
	}

	mPub, err := svc.Create(ctx, alice, CreateReq{
		Content:    "公开学习笔记：深入理解计算机系统 #读书",
		Visibility: "public",
	})
	if err != nil {
		t.Fatal(err)
	}

	// >= 3-rune Chinese FTS5 trigram search
	res, _, err := svc.List(ctx, alice, ListOpts{Query: "文件快递"})
	if err != nil || len(res) != 1 || res[0].ID != m1.ID {
		t.Fatalf("FTS5 trigram failed: len=%d err=%v", len(res), err)
	}
	// Verify tags & attachments returned in single query (no N+1)
	if len(res[0].Tags) != 2 || len(res[0].Attachments) != 1 {
		t.Fatalf("expected hydrated tags/attachments in List: %+v", res[0])
	}

	// 1-2 rune fallback LIKE search
	resShort, _, err := svc.List(ctx, alice, ListOpts{Query: "读书"})
	if err != nil || len(resShort) != 2 {
		t.Fatalf("short LIKE query expected 2 hits, got %d (err=%v)", len(resShort), err)
	}

	// FTS syntax injection attempts must NEVER error or bypass visibility
	for _, inj := range []string{`" OR 1=1 --`, `NEAR(a b)`, `*foo*`, `content:secret`} {
		if _, _, err := svc.List(ctx, bob, ListOpts{Query: inj}); err != nil {
			t.Fatalf("FTS injection %q caused SQL error: %v", inj, err)
		}
	}

	// Visibility isolation: Bob and Anon cannot see Alice's private memo
	if _, err := svc.GetByUID(ctx, anon, m1.UID); err == nil {
		t.Fatal("anon must not access private memo")
	}
	if _, err := svc.GetByUID(ctx, bob, m1.UID); err == nil {
		t.Fatal("bob must not access alice private memo")
	}
	if got, err := svc.GetByUID(ctx, anon, mPub.UID); err != nil || got.UID != mPub.UID {
		t.Fatalf("anon should access public memo: %v", err)
	}
}

func TestMemoSecurityPaginationSearchAndCleanup(t *testing.T) {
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
	u1, _ := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "alice", "password123")
	u2, _ := db.CreateUser(ctx, "bob", "hash", "user", "")
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	svc := New(db, g)
	shareSvc := share.New(db, g, authSvc, cfg)
	alice := access.Principal{UserID: u1.ID, Username: u1.Username, Role: u1.Role}
	bob := access.Principal{UserID: u2.ID, Username: u2.Username, Role: u2.Role}

	// 1. Cross-tenant attachment validation (P0)
	badAtts := []Attachment{
		{MountID: access.ManagedMountID, Path: fmt.Sprintf("memos/%d/secret.png", u1.ID), Name: "secret.png"},
		{MountID: access.ManagedMountID, Path: "inbox/localsend/secret.txt", Name: "secret.txt"},
		{MountID: access.ManagedMountID, Path: fmt.Sprintf("memos/%d/../%d/secret.png", u2.ID, u1.ID), Name: "secret.png"},
		{MountID: access.ManagedMountID, Path: fmt.Sprintf("memos/%d", u2.ID), Name: "dir"},
		{MountID: "home", Path: "secret.txt", Name: "secret.txt"}, // bob has no ACL on home
	}
	for _, ba := range badAtts {
		if _, err := svc.Create(ctx, bob, CreateReq{Content: "steal", Attachments: []Attachment{ba}}); !errors.Is(err, access.ErrForbidden) {
			t.Fatalf("expected ErrForbidden for bad attachment %+v, got %v", ba, err)
		}
	}

	// Bob CAN attach his own managed file under memos/<bob_id>/
	bobOwnMemo, err := svc.Create(ctx, bob, CreateReq{
		Content: "bob own file",
		Attachments: []Attachment{{
			MountID: access.ManagedMountID,
			Path:    fmt.Sprintf("memos/%d/own.png", u2.ID),
			Name:    "own.png",
		}},
	})
	if err != nil {
		t.Fatalf("bob own attachment should succeed: %v", err)
	}
	// Bob CANNOT inject foreign attachment via Update
	stealList := []Attachment{{MountID: access.ManagedMountID, Path: fmt.Sprintf("memos/%d/secret.png", u1.ID), Name: "secret.png"}}
	if _, err := svc.Update(ctx, bob, bobOwnMemo.ID, UpdateReq{Attachments: &stealList}); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on Update with foreign attachment, got %v", err)
	}

	// CreateWithTrustedAttachments allows server-authorized inbox attachment, and Update preserves it
	inboxAtt := Attachment{MountID: access.ManagedMountID, Path: "inbox/localsend/from_inbox.txt", Name: "from_inbox.txt"}
	mInbox, err := svc.CreateWithTrustedAttachments(ctx, bob, CreateReq{
		Content:     "from inbox",
		Attachments: []Attachment{inboxAtt},
	})
	if err != nil {
		t.Fatalf("CreateWithTrustedAttachments failed: %v", err)
	}
	keepExisting := []Attachment{inboxAtt}
	newContent := "updated from inbox"
	if _, err := svc.Update(ctx, bob, mInbox.ID, UpdateReq{Content: &newContent, Attachments: &keepExisting}); err != nil {
		t.Fatalf("Update keeping existing trusted attachment failed: %v", err)
	}

	// 2. Token scope enforcement
	readOnlyTok := access.Principal{UserID: u1.ID, Username: u1.Username, Role: u1.Role, Scopes: []string{"files:read"}}
	if _, err := svc.Create(ctx, readOnlyTok, CreateReq{Content: "nope"}); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("Create with files:read scope: got %v, want ErrForbidden", err)
	}
	if _, _, err := svc.List(ctx, readOnlyTok, ListOpts{}); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("List with files:read scope: got %v, want ErrForbidden", err)
	}
	if _, err := svc.Update(ctx, readOnlyTok, bobOwnMemo.ID, UpdateReq{Content: &newContent}); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("Update with files:read scope: got %v, want ErrForbidden", err)
	}
	if err := svc.Delete(ctx, readOnlyTok, bobOwnMemo.ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("Delete with files:read scope: got %v, want ErrForbidden", err)
	}
	if _, err := svc.ShareAsCode(ctx, readOnlyTok, bobOwnMemo.ID, shareSvc, 3600, 1); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("ShareAsCode with files:read scope: got %v, want ErrForbidden", err)
	}

	// 3. Pinned memo cursor pagination (no duplicates, no skipped unpinned memos)
	var seededIDs []int64
	for i := 1; i <= 5; i++ {
		pinned := i == 2 || i == 4
		m, err := svc.Create(ctx, alice, CreateReq{
			Content: fmt.Sprintf("page-memo-%d", i),
			Pinned:  pinned,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Give distinct ascending created_at timestamps
		_, _ = db.WriteExec(ctx, "UPDATE memos SET created_at = ? WHERE id = ?", int64(1700000000+i*10), m.ID)
		seededIDs = append(seededIDs, m.ID)
	}
	// Expected order: m4 (pinned, 40), m2 (pinned, 20), m5 (unpinned, 50), m3 (unpinned, 30), m1 (unpinned, 10)
	wantOrder := []int64{seededIDs[3], seededIDs[1], seededIDs[4], seededIDs[2], seededIDs[0]}
	var gotOrder []int64
	var cursor int64
	for page := 0; page < 10; page++ {
		items, next, err := svc.List(ctx, alice, ListOpts{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			gotOrder = append(gotOrder, it.ID)
		}
		if next == 0 {
			break
		}
		cursor = next
	}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("pinned cursor pagination = %v, want %v", gotOrder, wantOrder)
	}

	// 4. Local timezone Date filter matches ActivityHeatmap
	localDate := time.Now().In(time.Local).Format("2006-01-02")
	mToday, err := svc.Create(ctx, alice, CreateReq{Content: "今天本地时区测试 alpha beta"})
	if err != nil {
		t.Fatal(err)
	}
	byDate, _, err := svc.List(ctx, alice, ListOpts{Date: localDate})
	if err != nil {
		t.Fatal(err)
	}
	foundToday := false
	for _, m := range byDate {
		if m.ID == mToday.ID {
			foundToday = true
		}
	}
	if !foundToday {
		t.Fatalf("Date=%s filter did not return memo created at local now", localDate)
	}

	// 5. FTS5 NUL-byte sanitization & multi-word search (mixed >=3-rune and <3-rune tokens)
	mSearch, err := svc.Create(ctx, alice, CreateReq{Content: "深度解析 Go 语言与分布式文件系统架构"})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"\x00\x00\x00", "分布式\x00文件", "分布式 Go 架构", "Go 架构 深度解析"} {
		hits, _, err := svc.List(ctx, alice, ListOpts{Query: q})
		if err != nil {
			t.Fatalf("search query %q failed: %v", q, err)
		}
		if q != "\x00\x00\x00" {
			matched := false
			for _, h := range hits {
				if h.ID == mSearch.ID {
					matched = true
				}
			}
			if !matched {
				t.Fatalf("search query %q did not match expected memo", q)
			}
		}
	}

	// 6. Managed file cleanup on Delete (only exclusive files removed; shared files preserved)
	memoDir := filepath.Join(cfg.StoreDir(), fmt.Sprintf("memos/%d", u1.ID))
	_ = os.MkdirAll(memoDir, 0o755)
	exclPath := filepath.Join(memoDir, "exclusive.txt")
	sharedPath := filepath.Join(memoDir, "shared.txt")
	_ = os.WriteFile(exclPath, []byte("only A"), 0o644)
	_ = os.WriteFile(sharedPath, []byte("both A and B"), 0o644)

	exclRel := fmt.Sprintf("memos/%d/exclusive.txt", u1.ID)
	sharedRel := fmt.Sprintf("memos/%d/shared.txt", u1.ID)
	mA, err := svc.Create(ctx, alice, CreateReq{
		Content: "memo A",
		Attachments: []Attachment{
			{MountID: access.ManagedMountID, Path: exclRel, Name: "exclusive.txt"},
			{MountID: access.ManagedMountID, Path: sharedRel, Name: "shared.txt"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mB, err := svc.Create(ctx, alice, CreateReq{
		Content: "memo B",
		Attachments: []Attachment{
			{MountID: access.ManagedMountID, Path: sharedRel, Name: "shared.txt"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, alice, mA.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(exclPath); !os.IsNotExist(err) {
		t.Fatalf("exclusive managed attachment should be deleted on Delete, stat err=%v", err)
	}
	if _, err := os.Stat(sharedPath); err != nil {
		t.Fatalf("shared managed attachment should remain while mB exists, stat err=%v", err)
	}
	if err := svc.Delete(ctx, alice, mB.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sharedPath); !os.IsNotExist(err) {
		t.Fatalf("shared managed attachment should be deleted once last memo is deleted, stat err=%v", err)
	}
}
