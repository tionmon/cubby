package access

import (
	"context"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

func TestParseDufsAuthRule(t *testing.T) {
	r, err := ParseDufsAuthRule("alice:secret@/:rw,/photos:r")
	if err != nil {
		t.Fatal(err)
	}
	if r.Anonymous || r.Username != "alice" || r.Password != "secret" || len(r.Rules) != 2 {
		t.Fatalf("unexpected parsed rule: %+v", r)
	}
	if r.Rules[0].PathPrefix != "/" || r.Rules[0].Perm != PermAll {
		t.Fatalf("rule 0 mismatch: %+v", r.Rules[0])
	}
	if r.Rules[1].PathPrefix != "/photos" || r.Rules[1].Perm != PermRead {
		t.Fatalf("rule 1 mismatch: %+v", r.Rules[1])
	}

	anon, err := ParseDufsAuthRule("@/public")
	if err != nil || !anon.Anonymous || anon.Rules[0].PathPrefix != "/public" || anon.Rules[0].Perm != PermRead {
		t.Fatalf("anon rule mismatch: %+v %v", anon, err)
	}
}

func TestGuardACLAndShareIsolation(t *testing.T) {
	dir := t.TempDir()
	serveDir := filepath.Join(dir, "files")
	_ = os.MkdirAll(filepath.Join(serveDir, "public"), 0o755)
	_ = os.MkdirAll(filepath.Join(serveDir, "private"), 0o755)
	_ = os.WriteFile(filepath.Join(serveDir, "public", "readme.txt"), []byte("public ok"), 0o644)
	_ = os.WriteFile(filepath.Join(serveDir, "private", "secret.txt"), []byte("top secret"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "files", Name: "files", Driver: "local", Source: "cli",
		Config: map[string]string{"path": serveDir},
	}}
	cfg.AuthRules = []string{
		"admin:adminpass@/:rw",
		"bob:bobpass@/public:rw,/private:r",
		"@/public:r",
	}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	authSvc, err := auth.NewService(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	bob, _ := db.GetUserByUsername(ctx, "bob")
	bobP := Principal{UserID: bob.ID, Username: "bob", Role: bob.Role}
	anonP := Principal{IsAnonymous: true}

	// Anonymous can read /public but CANNOT read /private or write /public
	if _, _, err := g.ForUser(ctx, anonP, "files", "public/readme.txt", PermRead); err != nil {
		t.Fatalf("anon should read /public: %v", err)
	}
	if _, _, err := g.ForUser(ctx, anonP, "files", "private/secret.txt", PermRead); err == nil {
		t.Fatal("anon must NOT read /private")
	}
	if _, _, err := g.ForUser(ctx, anonP, "files", "public/new.txt", PermWrite); err == nil {
		t.Fatal("anon must NOT write /public")
	}

	// Bob can read /private, cannot write /private, can write /public
	if _, _, err := g.ForUser(ctx, bobP, "files", "private/secret.txt", PermRead); err != nil {
		t.Fatalf("bob should read /private: %v", err)
	}
	if _, _, err := g.ForUser(ctx, bobP, "files", "private/new.txt", PermWrite); err == nil {
		t.Fatal("bob must NOT write /private")
	}
	if _, _, err := g.ForUser(ctx, bobP, "files", "public/new.txt", PermWrite); err != nil {
		t.Fatalf("bob should write /public: %v", err)
	}

	// Dropzone share MUST allow PermWrite and MUST DENY PermRead!
	now := time.Now().Unix()
	_, err = db.WriteExec(ctx, `
		INSERT INTO shares(id, kind, mount_id, path, minimal, revoked, created_at)
		VALUES('drop1', 'dropzone', 'files', 'public', 1, 0, ?)
	`, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.ForShare(ctx, "drop1", "", "", PermRead); err != ErrForbidden {
		t.Fatalf("dropzone read must return ErrForbidden, got %v", err)
	}
	h, _, err := g.ForShare(ctx, "drop1", "", "incoming.txt", PermWrite)
	if err != nil || h == nil {
		t.Fatalf("dropzone write should succeed: %v", err)
	}
	if _, _, err := h.List(ctx, "", "", 10); err != ErrForbidden {
		t.Fatalf("dropzone Handle.List must be forbidden, got %v", err)
	}

	// Expired share must be rejected
	_, err = db.WriteExec(ctx, `
		INSERT INTO shares(id, kind, mount_id, path, expires_at, revoked, created_at)
		VALUES('exp1', 'link', 'files', 'public', ?, 0, ?)
	`, now-10, now-20)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.ForShare(ctx, "exp1", "", "", PermRead); err != ErrShareExpired {
		t.Fatalf("expected ErrShareExpired, got %v", err)
	}

	// Password-locked share requires valid HMAC cookie
	pwHash, _ := auth.HashPassword("pw123")
	_, err = db.WriteExec(ctx, `
		INSERT INTO shares(id, kind, mount_id, path, password_hash, revoked, created_at)
		VALUES('locked1', 'link', 'files', 'public', ?, 0, ?)
	`, pwHash, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.ForShare(ctx, "locked1", "", "", PermRead); err != ErrShareLocked {
		t.Fatalf("expected ErrShareLocked, got %v", err)
	}
	sig := authSvc.SignShareUnlock("locked1")
	if _, _, err := g.ForShare(ctx, "locked1", sig, "", PermRead); err != nil {
		t.Fatalf("unlocked share should succeed: %v", err)
	}
}

// TestSingleGuardArchitecture enforces at test time that no package outside internal/access and internal/vfs
// directly constructs a VFS driver (vfs.NewLocal / vfs.NewS3 / vfs.NewWebDAV).
func TestSingleGuardArchitecture(t *testing.T) {
	root := filepath.Join("..", "..", "internal")
	fset := token.NewFileSet()
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		norm := filepath.ToSlash(p)
		if strings.Contains(norm, "/internal/access/") || strings.Contains(norm, "/internal/vfs/") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if _, err := parser.ParseFile(fset, p, src, 0); err != nil {
			return nil
		}
		s := string(src)
		for _, bad := range []string{"vfs.NewLocal(", "vfs.NewS3(", "vfs.NewWebDAV("} {
			if strings.Contains(s, bad) {
				t.Errorf("architecture violation in %s: direct call to %s bypasses access.Guard", p, bad)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSubtreeACLDenyCopyReloadAndCrockford(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "files")
	_ = os.MkdirAll(filepath.Join(mountDir, "public"), 0o755)
	_ = os.MkdirAll(filepath.Join(mountDir, "secret"), 0o755)
	_ = os.MkdirAll(filepath.Join(mountDir, "ro", "hidden"), 0o755)
	_ = os.MkdirAll(filepath.Join(mountDir, "rw"), 0o755)
	_ = os.WriteFile(filepath.Join(mountDir, "public", "ok.txt"), []byte("hello"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "secret", "flag.txt"), []byte("topsecret"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "ro", "doc.txt"), []byte("readonly-doc"), 0o644)
	_ = os.WriteFile(filepath.Join(mountDir, "ro", "hidden", "nope.txt"), []byte("denied"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "files", Name: "files", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, err := NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	bob, _ := db.CreateUser(ctx, "bob", "hash", "user", "")
	bobID := bob.ID
	// Grant bob rw on /, explicit DENY (0) on /secret and /ro/hidden, read-only on /ro
	_, _ = db.CreateACL(ctx, &bobID, "files", "/", uint8(PermAll))
	_, _ = db.CreateACL(ctx, &bobID, "files", "/secret", 0)
	_, _ = db.CreateACL(ctx, &bobID, "files", "/ro", uint8(PermRead))
	_, _ = db.CreateACL(ctx, &bobID, "files", "/ro/hidden", 0)

	bobP := Principal{UserID: bob.ID, Username: "bob", Role: "user"}

	// 1. Subtree ACL deny enforcement on Handle returned by ForUser("", PermAll)
	h, _, err := g.ForUser(ctx, bobP, "files", "", PermRead)
	if err != nil {
		t.Fatalf("ForUser root failed: %v", err)
	}
	entries, _, err := h.List(ctx, "", "", 100)
	if err != nil {
		t.Fatalf("List root failed: %v", err)
	}
	for _, e := range entries {
		if e.Name == "secret" {
			t.Fatal("List must filter out denied subtree /secret")
		}
	}
	if _, err := h.Open(ctx, "secret/flag.txt"); err != ErrForbidden {
		t.Fatalf("Open on denied descendant expected ErrForbidden, got %v", err)
	}
	if _, err := h.Stat(ctx, "secret/flag.txt"); err != ErrForbidden {
		t.Fatalf("Stat on denied descendant expected ErrForbidden, got %v", err)
	}
	if _, err := h.Create(ctx, "ro/new.txt", 3); err != ErrForbidden {
		t.Fatalf("Create on read-only descendant expected ErrForbidden, got %v", err)
	}
	if err := h.Mkdir(ctx, "ro/sub"); err != ErrForbidden {
		t.Fatalf("Mkdir on read-only descendant expected ErrForbidden, got %v", err)
	}
	if err := h.Remove(ctx, "ro/doc.txt", false); err != ErrForbidden {
		t.Fatalf("Remove on read-only descendant expected ErrForbidden, got %v", err)
	}
	if err := h.Remove(ctx, "ro", true); err != ErrForbidden {
		t.Fatalf("recursive Remove with denied descendant expected ErrForbidden, got %v", err)
	}
	if err := h.Rename(ctx, "ro", "ro_moved"); err != ErrForbidden {
		t.Fatalf("Rename of dir with denied descendant expected ErrForbidden, got %v", err)
	}

	// 2. Guard.Copy: RO -> RW succeeds and skips denied subtree /ro/hidden!
	if err := g.Copy(ctx, bobP, "files", "ro/doc.txt", "rw/doc_copy.txt"); err != nil {
		t.Fatalf("Guard.Copy RO file to RW failed: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(mountDir, "rw", "doc_copy.txt")); err != nil || string(b) != "readonly-doc" {
		t.Fatalf("copied file mismatch: %q %v", b, err)
	}
	if err := g.Copy(ctx, bobP, "files", "ro", "rw/ro_copy"); err != nil {
		t.Fatalf("Guard.Copy RO dir to RW failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mountDir, "rw", "ro_copy", "doc.txt")); err != nil {
		t.Fatalf("expected readable file copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(mountDir, "rw", "ro_copy", "hidden")); !os.IsNotExist(err) {
		t.Fatal("denied subtree /ro/hidden must NOT be copied into writable dir")
	}
	if err := g.Copy(ctx, bobP, "files", "ro/doc.txt", "ro/doc2.txt"); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden copying into RO dir, got %v", err)
	}

	// 3. Crockford pickup code normalization in ForShare
	now := time.Now().Unix()
	_, err = db.WriteExec(ctx, `
		INSERT INTO shares(id, kind, code, mount_id, path, minimal, revoked, created_at)
		VALUES('sh-code1', 'code', 'AB1109', 'files', 'public', 1, 0, ?)
	`, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{"AB1-109", "ab-i l o 9", "ab1109"} {
		shH, sa, err := g.ForShare(ctx, tok, "", "ok.txt", PermRead)
		if err != nil || shH == nil || sa.ShareID != "sh-code1" {
			t.Fatalf("ForShare(%q) failed: sa=%+v err=%v", tok, sa, err)
		}
	}

	// 4. Scoped ListMountsForUser
	noReadP := Principal{UserID: bob.ID, Username: "bob", Role: "user", Scopes: []string{"memos"}}
	ms, err := g.ListMountsForUser(ctx, noReadP)
	if err != nil || len(ms) != 0 {
		t.Fatalf("expected empty mount list for memos-only token, got %+v %v", ms, err)
	}
	sharesOnlyP := Principal{UserID: bob.ID, Username: "bob", Role: "user", Scopes: []string{"shares"}}
	ms, err = g.ListMountsForUser(ctx, sharesOnlyP)
	if err != nil || len(ms) != 0 {
		t.Fatalf("expected empty mount list for shares-only token, got %+v %v", ms, err)
	}
	readScopeP := Principal{UserID: bob.ID, Username: "bob", Role: "user", Scopes: []string{"files:read"}}
	ms, err = g.ListMountsForUser(ctx, readScopeP)
	if err != nil || len(ms) != 1 {
		t.Fatalf("expected 1 mount for files:read token, got %+v %v", ms, err)
	}

	// 5. Safe ReloadMounts keeps unchanged DB mount FS alive!
	dbDir1 := filepath.Join(dir, "db1")
	dbDir2 := filepath.Join(dir, "db2")
	_ = os.MkdirAll(dbDir1, 0o755)
	_ = os.MkdirAll(dbDir2, 0o755)
	_ = os.WriteFile(filepath.Join(dbDir1, "keep.txt"), []byte("still open"), 0o644)

	_ = db.SaveMount(ctx, store.MountRecord{
		ID: "db1", Name: "DB1", Driver: "local", Config: map[string]string{"path": dbDir1}, Source: "db", Sort: 1,
	})
	if err := g.ReloadMounts(ctx); err != nil {
		t.Fatal(err)
	}
	adminP := Principal{UserID: 1, Username: "admin", Role: "admin"}
	hDB1, _, err := g.ForUser(ctx, adminP, "db1", "", PermRead)
	if err != nil {
		t.Fatal(err)
	}
	fsBefore := g.getMount("db1").fs

	// Add second DB mount and rename DB1 metadata -> DB1's underlying FS must NOT be closed or replaced!
	_ = db.SaveMount(ctx, store.MountRecord{
		ID: "db1", Name: "DB1 Renamed", Driver: "local", Config: map[string]string{"path": dbDir1}, Source: "db", Sort: 1,
	})
	_ = db.SaveMount(ctx, store.MountRecord{
		ID: "db2", Name: "DB2", Driver: "local", Config: map[string]string{"path": dbDir2}, Source: "db", Sort: 2,
	})
	if err := g.ReloadMounts(ctx); err != nil {
		t.Fatal(err)
	}
	if g.getMount("db1").fs != fsBefore {
		t.Fatal("ReloadMounts replaced unchanged DB mount FS handle")
	}
	// Existing handle from before ReloadMounts must still read cleanly!
	rc, err := hDB1.Open(ctx, "keep.txt")
	if err != nil {
		t.Fatalf("existing Handle failed after ReloadMounts: %v", err)
	}
	_ = rc.Close()
}

func TestBootstrapCLIRulesAllMountsAndDefaultHomeDir(t *testing.T) {
	// 1. Multiple CLI mounts all receive empty-MountID ACL rules
	dir := t.TempDir()
	d1 := filepath.Join(dir, "m1")
	d2 := filepath.Join(dir, "m2")
	_ = os.MkdirAll(d1, 0o755)
	_ = os.MkdirAll(d2, 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data1")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{
		{ID: "m1", Name: "m1", Driver: "local", Source: "cli", Config: map[string]string{"path": d1}},
		{ID: "m2", Name: "m2", Driver: "local", Source: "cli", Config: map[string]string{"path": d2}},
	}
	cfg.AuthRules = []string{"alice:pass123@/:r"}

	db1, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db1.Close()
	ctx := context.Background()
	authSvc1, _ := auth.NewService(ctx, db1)
	g1, err := NewGuard(ctx, cfg, db1, authSvc1)
	if err != nil {
		t.Fatal(err)
	}
	defer g1.Close()

	alice, _ := db1.GetUserByUsername(ctx, "alice")
	aliceP := Principal{UserID: alice.ID, Username: "alice", Role: "user"}
	if _, _, err := g1.ForUser(ctx, aliceP, "m1", "", PermRead); err != nil {
		t.Fatalf("alice should have read access on m1: %v", err)
	}
	if _, _, err := g1.ForUser(ctx, aliceP, "m2", "", PermRead); err != nil {
		t.Fatalf("alice should have read access on m2: %v", err)
	}

	// 2. Default home mount uses data/files on fresh install
	cfg2 := config.Default()
	cfg2.DataDir = filepath.Join(dir, "data2")
	_ = cfg2.EnsureDataDirs()
	db2, _ := store.Open(cfg2.DBPath(), cfg2.SecretKeyPath())
	defer db2.Close()
	authSvc2, _ := auth.NewService(ctx, db2)
	g2, err := NewGuard(ctx, cfg2, db2, authSvc2)
	if err != nil {
		t.Fatal(err)
	}
	defer g2.Close()
	wantFresh := filepath.Join(cfg2.DataDir, "files")
	if got := g2.getMount("home").local.RootDir(); got != wantFresh {
		t.Fatalf("fresh default home mount dir = %q, want %q", got, wantFresh)
	}

	// 3. Default home mount preserves legacy data/store/files when it already exists
	cfg3 := config.Default()
	cfg3.DataDir = filepath.Join(dir, "data3")
	_ = cfg3.EnsureDataDirs()
	legacyDir := filepath.Join(cfg3.StoreDir(), "files")
	_ = os.MkdirAll(legacyDir, 0o755)
	db3, _ := store.Open(cfg3.DBPath(), cfg3.SecretKeyPath())
	defer db3.Close()
	authSvc3, _ := auth.NewService(ctx, db3)
	g3, err := NewGuard(ctx, cfg3, db3, authSvc3)
	if err != nil {
		t.Fatal(err)
	}
	defer g3.Close()
	if got := g3.getMount("home").local.RootDir(); got != legacyDir {
		t.Fatalf("legacy default home mount dir = %q, want %q", got, legacyDir)
	}
}
