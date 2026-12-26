package share

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

func TestCrockfordCodeUniformityAndNormalization(t *testing.T) {
	if got := NormalizeCode("ab-i l o 9"); got != "AB1109" {
		t.Fatalf("NormalizeCode mismatch: %q", got)
	}
	if got := FormatCode("ab12cd"); got != "AB1-2CD" {
		t.Fatalf("FormatCode 6 mismatch: %q", got)
	}

	// Uniformity chi-squared test across 32 alphabet symbols (10,000 * 6 = 60,000 draws)
	counts := make(map[byte]int, 32)
	seen := make(map[string]bool, 10000)
	for i := 0; i < 10000; i++ {
		c := NewCode(6)
		seen[c] = true
		for j := 0; j < len(c); j++ {
			counts[c[j]]++
		}
	}
	if len(seen) < 9990 {
		t.Fatalf("unexpectedly high collisions: unique=%d/10000", len(seen))
	}
	expected := 60000.0 / 32.0
	var chi2 float64
	for i := 0; i < len(CrockfordAlphabet); i++ {
		diff := float64(counts[CrockfordAlphabet[i]]) - expected
		chi2 += (diff * diff) / expected
	}
	// df=31, critical value at p=0.0001 is ~68; uniform generator typically < 55
	if chi2 > 70 || math.IsNaN(chi2) {
		t.Fatalf("chi-squared uniformity failed: chi2=%.2f", chi2)
	}
}

func TestAtomicDownloadConcurrencyAndCleanup(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(mountDir, 0o755)
	_ = os.WriteFile(filepath.Join(mountDir, "a.txt"), []byte("hello"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "home", Name: "home", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	u, _ := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "password123")
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	svc := New(db, g, authSvc, cfg)
	admin := access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role}

	// Create burn-after-reading pickup code (max_downloads = 1)
	sh, err := svc.Create(ctx, admin, CreateReq{
		Kind:          "code",
		TextContent:   "secret message",
		ExpireSeconds: 3600,
		MaxDownloads:  1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sh.Code) != 6 {
		t.Fatalf("expected 6-char code for 1h share, got %q", sh.Code)
	}

	// Add managed file
	item, err := svc.AddManagedFile(ctx, sh.ID, "note.txt", 5, strings.NewReader("12345"))
	if err != nil || item == nil {
		t.Fatalf("AddManagedFile failed: %v", err)
	}

	// Race 100 goroutines for the SINGLE allowed download!
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.ConsumeDownload(ctx, sh.ID); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected EXACTLY 1 successful download out of 100 concurrent racers, got %d", wins.Load())
	}

	// Exhausted share should be cleaned up along with managed files
	cleaned, err := svc.CleanExpired(ctx)
	if err != nil || cleaned != 1 {
		t.Fatalf("CleanExpired expected 1, got %d err=%v", cleaned, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StoreDir(), "shares", sh.ID)); !os.IsNotExist(err) {
		t.Fatal("expected managed share folder to be removed after expiry cleanup")
	}

	// Guest upload disabled by default
	if _, err := svc.CreateGuestShare(ctx, "1.2.3.4", "hi", "msg", 3600, 1, 10); err != ErrGuestDisabled {
		t.Fatalf("expected ErrGuestDisabled, got %v", err)
	}

	// Long-lived (>7 days) share auto-upgrades to 8-char code
	shLong, err := svc.Create(ctx, admin, CreateReq{
		Kind:          "code",
		TextContent:   "long",
		ExpireSeconds: 10 * 24 * 3600,
	})
	if err != nil || len(shLong.Code) != 8 {
		t.Fatalf("expected 8-char code for >7d share, got %q (err=%v)", shLong.Code, err)
	}
}

func TestMountRootShareGuestPolicyCheckOwnerAndInboxCleanup(t *testing.T) {
	dir := t.TempDir()
	mountDir := filepath.Join(dir, "home")
	_ = os.MkdirAll(mountDir, 0o755)
	_ = os.WriteFile(filepath.Join(mountDir, "hello.txt"), []byte("hi"), 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "home", Name: "home", Driver: "local", Source: "cli",
		Config: map[string]string{"path": mountDir},
	}}

	db, _ := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	uAdmin, _ := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "password123")
	uBob, _ := db.CreateUser(ctx, "bob", "hash", "user", "")
	g, _ := access.NewGuard(ctx, cfg, db, authSvc)
	defer g.Close()

	svc := New(db, g, authSvc, cfg)
	admin := access.Principal{UserID: uAdmin.ID, Username: uAdmin.Username, Role: uAdmin.Role}

	// 1. Sharing mount root when MountID != "" and Path == "" and len(Paths) == 0
	rootShare, err := svc.Create(ctx, admin, CreateReq{
		Kind:    "link",
		MountID: "home",
	})
	if err != nil {
		t.Fatalf("mount root share failed: %v", err)
	}
	if rootShare.MountID != "home" || rootShare.Path != "" || !rootShare.IsDir {
		t.Fatalf("expected mount root dir share, got %+v", rootShare)
	}

	// 2. GuestPolicy parses both human-readable sizes and plain byte integers
	_ = db.SetSetting(ctx, "guest.max_file_size", "10MiB")
	_ = db.SetSetting(ctx, "guest.quota", "500MB")
	pol := svc.GuestPolicy(ctx)
	if pol.MaxFileSize != 10*1024*1024 || pol.Quota != 500_000_000 {
		t.Fatalf("GuestPolicy human-readable mismatch: %+v", pol)
	}
	_ = db.SetSetting(ctx, "guest.max_file_size", "123456")
	_ = db.SetSetting(ctx, "guest.quota", "654321")
	pol2 := svc.GuestPolicy(ctx)
	if pol2.MaxFileSize != 123456 || pol2.Quota != 654321 {
		t.Fatalf("GuestPolicy integer mismatch: %+v", pol2)
	}

	// 3. CheckOwner
	if err := svc.CheckOwner(ctx, rootShare.ID, uAdmin.ID, true); err != nil {
		t.Fatalf("admin CheckOwner failed: %v", err)
	}
	if err := svc.CheckOwner(ctx, rootShare.ID, uAdmin.ID, false); err != nil {
		t.Fatalf("owner CheckOwner failed: %v", err)
	}
	if err := svc.CheckOwner(ctx, rootShare.ID, uBob.ID, false); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("non-owner CheckOwner got %v, want ErrForbidden", err)
	}
	if err := svc.CheckOwner(ctx, "nonexistent", uAdmin.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing CheckOwner got %v, want ErrNotFound", err)
	}

	// 4. DeleteInboxItem reclaims managed files under inbox/localsend/ and inbox/drops/
	lanDir := filepath.Join(cfg.StoreDir(), "inbox", "localsend")
	dropDir := filepath.Join(cfg.StoreDir(), "inbox", "drops")
	_ = os.MkdirAll(lanDir, 0o755)
	_ = os.MkdirAll(dropDir, 0o755)
	lanFile := filepath.Join(lanDir, "recv.txt")
	dropFile := filepath.Join(dropDir, "drop.txt")
	_ = os.WriteFile(lanFile, []byte("lan"), 0o644)
	_ = os.WriteFile(dropFile, []byte("drop"), 0o644)

	it1, err := svc.AddInboxItem(ctx, InboxItem{
		Source: "localsend", MountID: access.ManagedMountID, Path: "inbox/localsend/recv.txt", Name: "recv.txt", Size: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	it2, err := svc.AddInboxItem(ctx, InboxItem{
		Source: "dropzone", MountID: access.ManagedMountID, Path: "inbox/drops/drop.txt", Name: "drop.txt", Size: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteInboxItem(ctx, it1.ID, uAdmin.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteInboxItem(ctx, it2.ID, uAdmin.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lanFile); !os.IsNotExist(err) {
		t.Fatalf("expected localsend inbox file to be deleted, err=%v", err)
	}
	if _, err := os.Stat(dropFile); !os.IsNotExist(err) {
		t.Fatalf("expected drops inbox file to be deleted, err=%v", err)
	}
}
