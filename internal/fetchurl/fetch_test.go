package fetchurl

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

type fetchTestEnv struct {
	ctx     context.Context
	db      *store.DB
	rwDir   string
	roDir   string
	tempDir string
	guard   *access.Guard
	admin   access.Principal
	bob     access.Principal
}

func setupFetchEnv(t *testing.T) *fetchTestEnv {
	t.Helper()
	dir := t.TempDir()
	rwDir := filepath.Join(dir, "home")
	roDir := filepath.Join(dir, "ro")
	_ = os.MkdirAll(rwDir, 0o755)
	_ = os.MkdirAll(roDir, 0o755)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	if err := cfg.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	cfg.QuickMounts = []config.MountSpec{
		{ID: "home", Name: "Home", Driver: "local", Source: "cli", Config: map[string]string{"path": rwDir}},
		{ID: "ro", Name: "RO", Driver: "local", ReadOnly: true, Source: "cli", Config: map[string]string{"path": roDir}},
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
	uAdmin, err := authSvc.CompleteSetup(ctx, authSvc.SetupToken(), "admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	uBob, err := db.CreateUser(ctx, "bob", "hash", "user", "")
	if err != nil {
		t.Fatal(err)
	}
	uid := uBob.ID
	if _, err := db.CreateACL(ctx, &uid, "home", "/", uint8(access.PermAll)); err != nil {
		t.Fatal(err)
	}

	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })

	return &fetchTestEnv{
		ctx:     ctx,
		db:      db,
		rwDir:   rwDir,
		roDir:   roDir,
		tempDir: filepath.Join(dir, "tmp"),
		guard:   g,
		admin:   access.Principal{UserID: uAdmin.ID, Username: uAdmin.Username, Role: uAdmin.Role},
		bob:     access.Principal{UserID: uBob.ID, Username: uBob.Username, Role: uBob.Role},
	}
}

func waitTask(t *testing.T, svc *Service, id string, userID int64, isAdmin bool) Task {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tk, ok := svc.Get(id, userID, isAdmin)
		if !ok {
			t.Fatalf("task %s disappeared", id)
		}
		if tk.Status == StatusDone || tk.Status == StatusError {
			return *tk
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for task %s", id)
	return Task{}
}

func TestIsSafeRemoteAddr(t *testing.T) {
	cases := []struct {
		ip   string
		safe bool
	}{
		// Loopback
		{"127.0.0.1", false},
		{"127.255.255.254", false},
		{"::1", false},
		{"::ffff:127.0.0.1", false},
		// Unspecified / 0.0.0.0/8
		{"0.0.0.0", false},
		{"0.1.2.3", false},
		{"::", false},
		{"::ffff:0.0.0.0", false},
		// Link-local & cloud metadata
		{"169.254.169.254", false},
		{"169.254.0.1", false},
		{"fe80::1", false},
		{"fe80::1%eth0", false},
		{"::ffff:169.254.169.254", false},
		{"fd00:ec2::254", false},
		{"100.100.100.200", false},
		// Multicast & broadcast & NAT64 wrapping unsafe IPv4
		{"224.0.0.1", false},
		{"239.255.255.250", false},
		{"ff02::1", false},
		{"ff01::1", false},
		{"::ffff:224.0.0.1", false},
		{"255.255.255.255", false},
		{"64:ff9b::127.0.0.1", false},
		{"64:ff9b::169.254.169.254", false},
		// Safe public addresses
		{"93.184.216.34", true},
		{"1.1.1.1", true},
		{"2606:2800:220:1:248:1893:25c8:1946", true},
	}

	for _, tc := range cases {
		addr, err := netip.ParseAddr(tc.ip)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.ip, err)
		}
		if got := isSafeRemoteAddr(addr); got != tc.safe {
			t.Errorf("isSafeRemoteAddr(%q) = %v, want %v", tc.ip, got, tc.safe)
		}
	}
}

func TestSSRFAndAuthValidation(t *testing.T) {
	env := setupFetchEnv(t)
	svc := New(env.guard, 1<<20) // allowLoopback=false!

	// Anonymous rejected
	if _, err := svc.Start(env.ctx, access.Principal{IsAnonymous: true}, "https://example.com/a.txt", "home", "", ""); !errors.Is(err, access.ErrUnauthenticated) {
		t.Fatalf("anonymous expected ErrUnauthenticated, got %v", err)
	}
	// Read-only mount rejected
	if _, err := svc.Start(env.ctx, env.admin, "https://example.com/a.txt", "ro", "", ""); !errors.Is(err, access.ErrReadOnly) {
		t.Fatalf("ro mount expected ErrReadOnly, got %v", err)
	}

	// Bad schemes rejected synchronously
	for _, bad := range []string{"", "file:///etc/passwd", "ftp://example.com/a", "gopher://127.0.0.1:70/", "javascript:alert(1)"} {
		if _, err := svc.Start(env.ctx, env.admin, bad, "home", "", ""); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("url %q expected ErrInvalidURL, got %v", bad, err)
		}
	}

	// Blocked IP literals rejected synchronously
	for _, blocked := range []string{
		"http://127.0.0.1:8080/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/secret",
		"http://[::ffff:127.0.0.1]/secret",
		"http://[::ffff:169.254.169.254]/secret",
		"http://0.0.0.0/secret",
		"http://[fe80::1]/secret",
	} {
		if _, err := svc.Start(env.ctx, env.admin, blocked, "home", "", ""); !errors.Is(err, ErrUnsafeAddress) {
			t.Fatalf("url %q expected ErrUnsafeAddress, got %v", blocked, err)
		}
	}

	// DNS resolution returning mixed public + loopback IP must be rejected by DialContext!
	svc.lookupIP = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP("93.184.216.34")},
			{IP: net.ParseIP("127.0.0.1")},
		}, nil
	}
	tk, err := svc.Start(env.ctx, env.admin, "http://rebind.example.test/file.bin", "home", "", "")
	if err != nil {
		t.Fatalf("Start unexpected error: %v", err)
	}
	done := waitTask(t, svc, tk.ID, env.admin.UserID, true)
	if done.Status != StatusError || !strings.Contains(done.Error, "SSRF") {
		t.Fatalf("expected SSRF error for mixed DNS resolution, got %+v", done)
	}
}

func TestFetchSuccessRedirectsCollisionAndOnSaved(t *testing.T) {
	env := setupFetchEnv(t)

	mux := http.NewServeMux()
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/final/data.txt", http.StatusFound)
	})
	mux.HandleFunc("/final/data.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="report.txt"`)
		_, _ = w.Write([]byte("hello fetched world"))
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	mux.HandleFunc("/bad-scheme-redirect", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "file:///etc/passwd")
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/imds-redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	svc := New(env.guard, 1<<20)
	svc.allowLoopback = true

	var (
		savedMu   sync.Mutex
		savedLogs []string
	)
	svc.OnSaved = func(mountID, relPath, name string, size int64) {
		savedMu.Lock()
		savedLogs = append(savedLogs, fmt.Sprintf("%s:%s:%s:%d", mountID, relPath, name, size))
		savedMu.Unlock()
	}

	// 1. Fetch through valid redirect + Content-Disposition filename
	tk1, err := svc.Start(env.ctx, env.admin, ts.URL+"/redirect", "home", "downloads/2026", "")
	if err != nil {
		t.Fatal(err)
	}
	res1 := waitTask(t, svc, tk1.ID, env.admin.UserID, true)
	if res1.Status != StatusDone || res1.Filename != "report.txt" || res1.Path != "downloads/2026/report.txt" || res1.Loaded != 19 || res1.Total != 19 {
		t.Fatalf("unexpected task1 result: %+v", res1)
	}
	gotBytes, err := os.ReadFile(filepath.Join(env.rwDir, "downloads", "2026", "report.txt"))
	if err != nil || string(gotBytes) != "hello fetched world" {
		t.Fatalf("saved file mismatch: %q err=%v", string(gotBytes), err)
	}

	// Verify Task JSON tags
	rawJSON, _ := json.Marshal(res1)
	var obj map[string]any
	_ = json.Unmarshal(rawJSON, &obj)
	for _, k := range []string{"id", "user_id", "url", "mount_id", "path", "filename", "status", "loaded", "total", "created_at", "done_at"} {
		if _, ok := obj[k]; !ok {
			t.Fatalf("missing JSON key %q in %s", k, string(rawJSON))
		}
	}

	// 2. Second fetch to same directory gets non-colliding filename report (1).txt
	tk2, err := svc.Start(env.ctx, env.admin, ts.URL+"/redirect", "home", "downloads/2026", "")
	if err != nil {
		t.Fatal(err)
	}
	res2 := waitTask(t, svc, tk2.ID, env.admin.UserID, true)
	if res2.Status != StatusDone || res2.Filename != "report (1).txt" {
		t.Fatalf("expected non-colliding report (1).txt, got %+v", res2)
	}

	savedMu.Lock()
	if len(savedLogs) != 2 {
		t.Fatalf("expected 2 OnSaved calls, got %v", savedLogs)
	}
	savedMu.Unlock()

	// 3. Too many redirects rejected
	tkLoop, err := svc.Start(env.ctx, env.admin, ts.URL+"/loop", "home", "", "")
	if err != nil {
		t.Fatal(err)
	}
	resLoop := waitTask(t, svc, tkLoop.ID, env.admin.UserID, true)
	if resLoop.Status != StatusError || !strings.Contains(resLoop.Error, "too many redirects") {
		t.Fatalf("expected too many redirects error, got %+v", resLoop)
	}

	// 4. Redirect to file:// scheme rejected
	tkScheme, err := svc.Start(env.ctx, env.admin, ts.URL+"/bad-scheme-redirect", "home", "", "")
	if err != nil {
		t.Fatal(err)
	}
	resScheme := waitTask(t, svc, tkScheme.ID, env.admin.UserID, true)
	if resScheme.Status != StatusError {
		t.Fatalf("expected error on file:// redirect, got %+v", resScheme)
	}

	// 5. Redirect to IMDS 169.254.169.254 rejected even when allowLoopback=true!
	tkIMDS, err := svc.Start(env.ctx, env.admin, ts.URL+"/imds-redirect", "home", "", "")
	if err != nil {
		t.Fatal(err)
	}
	resIMDS := waitTask(t, svc, tkIMDS.ID, env.admin.UserID, true)
	if resIMDS.Status != StatusError || !strings.Contains(resIMDS.Error, "SSRF") {
		t.Fatalf("expected SSRF block on IMDS redirect, got %+v", resIMDS)
	}
}

func TestOversizeCleanupRingBufferAndIsolation(t *testing.T) {
	env := setupFetchEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chunked-huge":
			// Force chunked transfer (unknown Content-Length) exceeding 1024-byte cap.
			fl, _ := w.(http.Flusher)
			chunk := strings.Repeat("X", 512)
			for i := 0; i < 4; i++ {
				_, _ = w.Write([]byte(chunk))
				if fl != nil {
					fl.Flush()
				}
			}
		case "/small":
			_, _ = w.Write([]byte("ok"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	svc := New(env.guard, 1024)
	svc.allowLoopback = true

	var called bool
	svc.OnSaved = func(mountID, relPath, name string, size int64) {
		called = true
	}

	tkBig, err := svc.Start(env.ctx, env.admin, ts.URL+"/chunked-huge", "home", "partial", "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	resBig := waitTask(t, svc, tkBig.ID, env.admin.UserID, true)
	if resBig.Status != StatusError || !strings.Contains(resBig.Error, "exceed") {
		t.Fatalf("expected oversize error, got %+v", resBig)
	}
	if called {
		t.Fatal("OnSaved must not fire on failed oversize fetch")
	}
	// Partial file MUST have been rolled back.
	if _, err := os.Stat(filepath.Join(env.rwDir, "partial", "big.bin")); !os.IsNotExist(err) {
		t.Fatalf("expected partial oversize file to be removed, stat err=%v", err)
	}

	// User isolation + 50-task ring buffer cap
	svc.OnSaved = nil
	tkBob, err := svc.Start(env.ctx, env.bob, ts.URL+"/small", "home", "bobdir", "bob.txt")
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, svc, tkBob.ID, env.bob.UserID, false)

	// Admin sees Bob's task; Bob cannot see Admin's task
	if _, ok := svc.Get(tkBob.ID, env.admin.UserID, true); !ok {
		t.Fatal("admin should see bob's task")
	}
	if _, ok := svc.Get(tkBig.ID, env.bob.UserID, false); ok {
		t.Fatal("bob must not see admin's task")
	}
	bobList := svc.List(env.bob.UserID, false)
	if len(bobList) != 1 || bobList[0].ID != tkBob.ID {
		t.Fatalf("unexpected bob task list: %+v", bobList)
	}

	// Push 55 more tasks to verify bounded ring keeps strictly <= 50 latest tasks
	ids := make([]string, 0, 55)
	for i := 0; i < 55; i++ {
		tk, err := svc.Start(env.ctx, env.admin, ts.URL+"/small", "home", "ring", fmt.Sprintf("f%d.txt", i))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, tk.ID)
	}
	for _, id := range ids {
		if tk, ok := svc.Get(id, env.admin.UserID, true); ok {
			if tk.Status == StatusPending || tk.Status == StatusRunning {
				waitTask(t, svc, id, env.admin.UserID, true)
			}
		}
	}
	all := svc.List(env.admin.UserID, true)
	if len(all) != maxStoredTasks {
		t.Fatalf("expected ring capped at %d, got %d", maxStoredTasks, len(all))
	}
	// Oldest tasks (tkBig, tkBob, ids[0..4]) should be evicted; newest ids[54] must be first.
	if all[0].ID != ids[len(ids)-1] {
		t.Fatalf("expected newest task %s first, got %s", ids[len(ids)-1], all[0].ID)
	}
	if _, ok := svc.Get(tkBig.ID, env.admin.UserID, true); ok {
		t.Fatal("expected oldest task to be evicted from ring")
	}
}

func waitJobIdle(t *testing.T, svc *Service, p access.Principal, jobID int64) (*Job, Run) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := svc.GetJob(context.Background(), p, jobID)
		if err != nil {
			t.Fatalf("GetJob(%d) failed: %v", jobID, err)
		}
		if !j.Running && j.LastStatus != "" && j.LastStatus != RunStatusRunning {
			runs, _, _, rerr := svc.ListRuns(context.Background(), p, &jobID, 5, 0)
			if rerr != nil {
				t.Fatalf("ListRuns(%d) failed: %v", jobID, rerr)
			}
			if len(runs) > 0 && runs[0].Status != RunStatusRunning {
				return j, runs[0]
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %d to finish", jobID)
	return nil, Run{}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func boolPtr(v bool) *bool    { return &v }
func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }
func strPtr(v string) *string { return &v }

func TestHashProbeAnd304NotModified(t *testing.T) {
	env := setupFetchEnv(t)

	var (
		mu          sync.Mutex
		bodyContent = "version-1-content"
		etag        = ""
		serve304    = false
		gotIfNone   = ""
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		c := bodyContent
		et := etag
		s304 := serve304
		gotIfNone = r.Header.Get("If-None-Match")
		mu.Unlock()

		if s304 && et != "" && r.Header.Get("If-None-Match") == et {
			w.Header().Set("ETag", et)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if et != "" {
			w.Header().Set("ETag", et)
		}
		_, _ = w.Write([]byte(c))
	}))
	defer ts.Close()

	svc := NewWithStore(env.db, env.guard, env.tempDir, 1<<20)
	svc.allowLoopback = true

	var (
		hookMu         sync.Mutex
		overwriteSnaps []string
		savedCount     int
	)
	svc.OnBeforeOverwrite = func(ctx context.Context, p access.Principal, mountID, relPath string) {
		// Verify previous content is still intact when OnBeforeOverwrite runs!
		b, err := os.ReadFile(filepath.Join(env.rwDir, filepath.FromSlash(relPath)))
		hookMu.Lock()
		if err == nil {
			overwriteSnaps = append(overwriteSnaps, string(b))
		} else {
			overwriteSnaps = append(overwriteSnaps, "ERR:"+err.Error())
		}
		hookMu.Unlock()
	}
	svc.OnSaved = func(mountID, relPath, name string, size int64) {
		hookMu.Lock()
		savedCount++
		hookMu.Unlock()
	}

	// 1st fetch: writes file -> success, no OnBeforeOverwrite
	job, run1Init, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		Name:         "Rules Mirror",
		URL:          ts.URL + "/rules.yaml",
		MountID:      "home",
		Dir:          "mirrors",
		Filename:     "rules.yaml",
		Mode:         ModeRecurring,
		ScheduleKind: ScheduleInterval,
		IntervalSec:  300,
		DetectMode:   DetectHash,
		RunNow:       boolPtr(true),
	})
	if err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}
	if run1Init == nil {
		t.Fatal("expected initial Run when RunNow=true")
	}
	j1, r1 := waitJobIdle(t, svc, env.admin, job.ID)
	if r1.Status != RunStatusSuccess || j1.LastStatus != RunStatusSuccess {
		t.Fatalf("1st fetch expected success, got job=%+v run=%+v", j1, r1)
	}
	if j1.LastSHA256 != sha256Hex("version-1-content") || r1.SHA256 != sha256Hex("version-1-content") {
		t.Fatalf("unexpected sha256: job=%s run=%s", j1.LastSHA256, r1.SHA256)
	}
	hookMu.Lock()
	if len(overwriteSnaps) != 0 || savedCount != 1 {
		t.Fatalf("1st fetch expected 0 overwrites and 1 save, got %d / %d", len(overwriteSnaps), savedCount)
	}
	hookMu.Unlock()

	// 2nd fetch: identical content (HTTP 200) -> unchanged, NO overwrite & NO OnSaved
	if _, err := svc.TriggerJob(env.ctx, env.admin, job.ID); err != nil {
		t.Fatalf("2nd TriggerJob failed: %v", err)
	}
	j2, r2 := waitJobIdle(t, svc, env.admin, job.ID)
	if r2.Status != RunStatusUnchanged || j2.LastStatus != RunStatusUnchanged {
		t.Fatalf("2nd fetch expected unchanged, got job=%+v run=%+v", j2, r2)
	}
	hookMu.Lock()
	if len(overwriteSnaps) != 0 || savedCount != 1 {
		t.Fatalf("2nd fetch must not overwrite or call OnSaved, got %d / %d", len(overwriteSnaps), savedCount)
	}
	hookMu.Unlock()

	// 3rd fetch: modified content + ETag -> success, triggers OnBeforeOverwrite & updates SHA-256
	mu.Lock()
	bodyContent = "version-2-updated-content"
	etag = `"etag-v2"`
	mu.Unlock()

	if _, err := svc.TriggerJob(env.ctx, env.admin, job.ID); err != nil {
		t.Fatalf("3rd TriggerJob failed: %v", err)
	}
	j3, r3 := waitJobIdle(t, svc, env.admin, job.ID)
	if r3.Status != RunStatusSuccess || j3.LastStatus != RunStatusSuccess {
		t.Fatalf("3rd fetch expected success, got job=%+v run=%+v", j3, r3)
	}
	if j3.LastSHA256 != sha256Hex("version-2-updated-content") {
		t.Fatalf("3rd fetch sha256 not updated: %s", j3.LastSHA256)
	}
	gotDisk, err := os.ReadFile(filepath.Join(env.rwDir, "mirrors", "rules.yaml"))
	if err != nil || string(gotDisk) != "version-2-updated-content" {
		t.Fatalf("disk content mismatch: %q err=%v", string(gotDisk), err)
	}
	hookMu.Lock()
	if len(overwriteSnaps) != 1 || overwriteSnaps[0] != "version-1-content" || savedCount != 2 {
		t.Fatalf("expected OnBeforeOverwrite to snapshot v1 content, got snaps=%v saved=%d", overwriteSnaps, savedCount)
	}
	hookMu.Unlock()

	// 4th fetch: HTTP 304 Not Modified -> unchanged without body download or overwrite
	mu.Lock()
	serve304 = true
	mu.Unlock()

	if _, err := svc.TriggerJob(env.ctx, env.admin, job.ID); err != nil {
		t.Fatalf("4th TriggerJob failed: %v", err)
	}
	j4, r4 := waitJobIdle(t, svc, env.admin, job.ID)
	if r4.Status != RunStatusUnchanged || j4.LastStatus != RunStatusUnchanged {
		t.Fatalf("4th fetch expected 304 unchanged, got job=%+v run=%+v", j4, r4)
	}
	mu.Lock()
	if gotIfNone != `"etag-v2"` {
		t.Fatalf("expected If-None-Match %q, got %q", `"etag-v2"`, gotIfNone)
	}
	mu.Unlock()
	hookMu.Lock()
	if len(overwriteSnaps) != 1 || savedCount != 2 {
		t.Fatalf("304 must not overwrite or save, got snaps=%v saved=%d", overwriteSnaps, savedCount)
	}
	hookMu.Unlock()

	// 5th test: new job targeting an ALREADY-EXISTING file on disk with empty LastSHA256 stream-hashes disk file -> unchanged!
	mu.Lock()
	serve304 = false
	etag = ""
	mu.Unlock()

	jobExisting, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:        ts.URL + "/rules.yaml",
		MountID:    "home",
		Dir:        "mirrors",
		Filename:   "rules.yaml",
		Mode:       ModeRecurring,
		DetectMode: DetectHash,
		RunNow:     boolPtr(true),
	})
	if err != nil {
		t.Fatalf("CreateJob existing failed: %v", err)
	}
	_, rEx := waitJobIdle(t, svc, env.admin, jobExisting.ID)
	if rEx.Status != RunStatusUnchanged {
		t.Fatalf("expected unchanged against pre-existing identical disk file, got %+v", rEx)
	}

	// 6th test: detect_mode="always" overwrites even when content is identical!
	jobAlways, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:        ts.URL + "/rules.yaml",
		MountID:    "home",
		Dir:        "mirrors",
		Filename:   "rules.yaml",
		Mode:       ModeRecurring,
		DetectMode: DetectAlways,
		RunNow:     boolPtr(true),
	})
	if err != nil {
		t.Fatalf("CreateJob always failed: %v", err)
	}
	_, rAlways := waitJobIdle(t, svc, env.admin, jobAlways.ID)
	if rAlways.Status != RunStatusSuccess {
		t.Fatalf("detect_mode=always expected success overwrite, got %+v", rAlways)
	}
	hookMu.Lock()
	if len(overwriteSnaps) != 2 || savedCount != 3 {
		t.Fatalf("detect_mode=always expected OnBeforeOverwrite & OnSaved, got snaps=%d saved=%d", len(overwriteSnaps), savedCount)
	}
	hookMu.Unlock()
}

func TestCustomFilenameAndOnceCollision(t *testing.T) {
	env := setupFetchEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/script":
			_, _ = w.Write([]byte("#!/bin/sh\necho hi\n"))
		case "/data.txt":
			_, _ = w.Write([]byte("payload"))
		case "/":
			_, _ = w.Write([]byte("root-body"))
		}
	}))
	defer ts.Close()

	svc := NewWithStore(env.db, env.guard, env.tempDir, 1<<20)
	svc.allowLoopback = true

	// Reject forbidden custom filenames
	for _, bad := range []string{"../evil.sh", "sub/a.sh", "a\\b.sh", "bad\x00.sh", ".."} {
		if _, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
			URL:      ts.URL + "/script",
			MountID:  "home",
			Filename: bad,
		}); err == nil {
			t.Fatalf("expected invalid filename %q to be rejected", bad)
		}
	}

	// Custom filename saved verbatim
	jobCustom, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:      ts.URL + "/script",
		MountID:  "home",
		Dir:      "scripts",
		Filename: "custom.sh",
		Mode:     ModeOnce,
	})
	if err != nil {
		t.Fatalf("CreateJob custom.sh failed: %v", err)
	}
	jCustom, rCustom := waitJobIdle(t, svc, env.admin, jobCustom.ID)
	if rCustom.Status != RunStatusSuccess || jCustom.LastPath != "scripts/custom.sh" || rCustom.Filename != "custom.sh" {
		t.Fatalf("unexpected custom filename result: job=%+v run=%+v", jCustom, rCustom)
	}
	b, err := os.ReadFile(filepath.Join(env.rwDir, "scripts", "custom.sh"))
	if err != nil || string(b) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("custom.sh file content mismatch: %q err=%v", string(b), err)
	}

	// Mode "once" without custom filename uses stem_1.ext on collision
	jOnce1, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:     ts.URL + "/data.txt",
		MountID: "home",
		Dir:     "once-dir",
		Mode:    ModeOnce,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, rOnce1 := waitJobIdle(t, svc, env.admin, jOnce1.ID)
	if rOnce1.Status != RunStatusSuccess || rOnce1.Filename != "data.txt" {
		t.Fatalf("once1 unexpected: %+v", rOnce1)
	}

	jOnce2, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:     ts.URL + "/data.txt",
		MountID: "home",
		Dir:     "once-dir",
		Mode:    ModeOnce,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, rOnce2 := waitJobIdle(t, svc, env.admin, jOnce2.ID)
	if rOnce2.Status != RunStatusSuccess || rOnce2.Filename != "data_1.txt" || rOnce2.Path != "once-dir/data_1.txt" {
		t.Fatalf("once2 expected data_1.txt, got %+v", rOnce2)
	}

	// Fallback filename when no custom name, no Content-Disposition, and root URL path
	jFallback, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:     ts.URL + "/",
		MountID: "home",
		Dir:     "fallback",
		Mode:    ModeOnce,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, rFallback := waitJobIdle(t, svc, env.admin, jFallback.ID)
	if rFallback.Status != RunStatusSuccess || rFallback.Filename != "downloaded-file" {
		t.Fatalf("expected downloaded-file fallback, got %+v", rFallback)
	}
}

func TestRetriesTransient503AndPermanent404(t *testing.T) {
	env := setupFetchEnv(t)

	var (
		flakyHits atomic.Int32
		notFound  atomic.Int32
		rateLimit atomic.Int32
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/flaky":
			n := flakyHits.Add(1)
			if n <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("try again"))
				return
			}
			_, _ = w.Write([]byte("recovered-on-third"))
		case "/missing":
			notFound.Add(1)
			http.NotFound(w, r)
		case "/ratelimit":
			rateLimit.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer ts.Close()

	svc := NewWithStore(env.db, env.guard, env.tempDir, 1<<20)
	svc.allowLoopback = true
	svc.retryScale = 5 * time.Millisecond // keep exponential backoff fast in tests

	// 1. Fails 2 times with 503 then succeeds on 3rd attempt
	jobFlaky, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:           ts.URL + "/flaky",
		MountID:       "home",
		Dir:           "retry",
		Filename:      "flaky.txt",
		Mode:          ModeOnce,
		MaxRetries:    intPtr(3),
		RetryDelaySec: intPtr(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	jFlaky, rFlaky := waitJobIdle(t, svc, env.admin, jobFlaky.ID)
	if rFlaky.Status != RunStatusSuccess || rFlaky.Attempts != 3 || jFlaky.FailCount != 0 {
		t.Fatalf("expected success on attempt 3, got job=%+v run=%+v", jFlaky, rFlaky)
	}
	if flakyHits.Load() != 3 {
		t.Fatalf("expected 3 HTTP hits, got %d", flakyHits.Load())
	}
	got, err := os.ReadFile(filepath.Join(env.rwDir, "retry", "flaky.txt"))
	if err != nil || string(got) != "recovered-on-third" {
		t.Fatalf("flaky file mismatch: %q err=%v", string(got), err)
	}

	// 2. Non-retryable 404 fails immediately on attempt 1
	job404, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:           ts.URL + "/missing",
		MountID:       "home",
		Dir:           "retry",
		Mode:          ModeOnce,
		MaxRetries:    intPtr(4),
		RetryDelaySec: intPtr(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	j404, r404 := waitJobIdle(t, svc, env.admin, job404.ID)
	if r404.Status != RunStatusError || r404.Attempts != 1 || j404.FailCount != 1 {
		t.Fatalf("404 expected error on attempt 1, got job=%+v run=%+v", j404, r404)
	}
	if notFound.Load() != 1 {
		t.Fatalf("404 must not retry, got %d hits", notFound.Load())
	}

	// 3. Retryable 429 exhausts all retries (max_retries=2 -> 3 total attempts)
	job429, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:           ts.URL + "/ratelimit",
		MountID:       "home",
		Dir:           "retry",
		Mode:          ModeOnce,
		MaxRetries:    intPtr(2),
		RetryDelaySec: intPtr(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, r429 := waitJobIdle(t, svc, env.admin, job429.ID)
	if r429.Status != RunStatusError || r429.Attempts != 3 || rateLimit.Load() != 3 {
		t.Fatalf("429 expected 3 attempts, got run=%+v hits=%d", r429, rateLimit.Load())
	}
}

func TestPerJobHTTPProxyEncryptionMaskingAndSSRF(t *testing.T) {
	env := setupFetchEnv(t)

	// Target server
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/secret-proxied.txt":
			_, _ = w.Write([]byte("fetched-via-forward-proxy"))
		case "/redirect-imds":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer targetSrv.Close()

	// Forward HTTP proxy server requiring Basic Proxy-Authorization
	expectedAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:topsecret99"))
	var (
		proxyMu       sync.Mutex
		proxyHits     int
		proxyAuthSeen string
		proxyTarget   string
	)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		proxyHits++
		proxyAuthSeen = r.Header.Get("Proxy-Authorization")
		proxyTarget = r.URL.String()
		proxyMu.Unlock()

		if r.Header.Get("Proxy-Authorization") != expectedAuth {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		outReq, err := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		resp, err := http.DefaultTransport.RoundTrip(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer proxySrv.Close()

	pu, _ := url.Parse(proxySrv.URL)
	rawProxyWithCreds := fmt.Sprintf("http://alice:topsecret99@%s", pu.Host)
	wantMasked := fmt.Sprintf("http://***@%s", pu.Host)

	// Unit-check MaskProxyURL directly
	if got := MaskProxyURL("http://user:pass@127.0.0.1:7890"); got != "http://***@127.0.0.1:7890" {
		t.Fatalf("MaskProxyURL with creds = %q", got)
	}
	if got := MaskProxyURL("http://127.0.0.1:7890"); got != "http://127.0.0.1:7890" {
		t.Fatalf("MaskProxyURL without creds = %q", got)
	}
	if got := MaskProxyURL("socks5h://u:p@[::1]:1080"); got != "socks5h://***@[::1]:1080" {
		t.Fatalf("MaskProxyURL ipv6 = %q", got)
	}
	if got := MaskProxyURL(""); got != "" {
		t.Fatalf("MaskProxyURL empty = %q", got)
	}

	// Validate SSRF blocking when allowLoopback=false EVEN WITH A VALID LOCAL PROXY!
	strictSvc := NewWithStore(env.db, env.guard, env.tempDir, 1<<20) // allowLoopback=false
	for _, blockedTarget := range []string{
		"http://127.0.0.1:8080/internal",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/secret",
		"http://localhost:8080/admin",
		"http://2130706433/secret",
	} {
		if _, _, err := strictSvc.CreateJob(env.ctx, env.admin, CreateJobReq{
			URL:      blockedTarget,
			MountID:  "home",
			ProxyURL: "http://127.0.0.1:7890",
			RunNow:   boolPtr(false),
		}); !errors.Is(err, ErrUnsafeAddress) {
			t.Fatalf("target %q with proxy expected ErrUnsafeAddress, got %v", blockedTarget, err)
		}
	}

	// Validate blocked proxy hosts (metadata, link-local, unspecified, invalid scheme)
	for _, badProxy := range []string{
		"ftp://127.0.0.1:21",
		"http://169.254.169.254:80",
		"http://[fe80::1]:7890",
		"socks5://100.100.100.200:1080",
		"socks5h://[fd00:ec2::254]:1080",
		"http://0.0.0.0:7890",
		"http://224.0.0.1:7890",
		"http:///missing-host",
	} {
		if _, _, err := strictSvc.CreateJob(env.ctx, env.admin, CreateJobReq{
			URL:      "https://example.com/file.txt",
			MountID:  "home",
			ProxyURL: badProxy,
			RunNow:   boolPtr(false),
		}); !errors.Is(err, ErrInvalidProxy) {
			t.Fatalf("bad proxy %q expected ErrInvalidProxy, got %v", badProxy, err)
		}
	}

	// Valid local & LAN proxy hosts MUST be accepted when target is public!
	for _, goodProxy := range []string{
		"http://127.0.0.1:7890",
		"socks5://192.168.1.2:1080",
		"socks5h://user:pass@[::1]:1080",
	} {
		j, _, err := strictSvc.CreateJob(env.ctx, env.admin, CreateJobReq{
			URL:      "https://example.com/file.txt",
			MountID:  "home",
			ProxyURL: goodProxy,
			RunNow:   boolPtr(false),
		})
		if err != nil {
			t.Fatalf("valid proxy %q unexpectedly failed: %v", goodProxy, err)
		}
		_ = strictSvc.DeleteJob(env.ctx, env.admin, j.ID)
	}

	// Execute real proxied fetch with allowLoopback=true for local httptest target
	svc := NewWithStore(env.db, env.guard, env.tempDir, 1<<20)
	svc.allowLoopback = true

	job, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		Name:     "Proxied Fetch",
		URL:      targetSrv.URL + "/secret-proxied.txt",
		MountID:  "home",
		Dir:      "proxied",
		Filename: "out.txt",
		Mode:     ModeOnce,
		ProxyURL: rawProxyWithCreds,
	})
	if err != nil {
		t.Fatalf("CreateJob with proxy failed: %v", err)
	}
	if !job.HasProxy || job.ProxyMasked != wantMasked {
		t.Fatalf("expected HasProxy=true ProxyMasked=%q, got HasProxy=%v ProxyMasked=%q", wantMasked, job.HasProxy, job.ProxyMasked)
	}

	jDone, rDone := waitJobIdle(t, svc, env.admin, job.ID)
	if rDone.Status != RunStatusSuccess || jDone.LastStatus != RunStatusSuccess {
		t.Fatalf("proxied fetch failed: job=%+v run=%+v", jDone, rDone)
	}

	// Verify request actually traversed the forward proxy with auth!
	proxyMu.Lock()
	hits := proxyHits
	authSeen := proxyAuthSeen
	targetSeen := proxyTarget
	proxyMu.Unlock()
	if hits != 1 || authSeen != expectedAuth || !strings.HasSuffix(targetSeen, "/secret-proxied.txt") {
		t.Fatalf("proxy verification failed: hits=%d auth=%q target=%q", hits, authSeen, targetSeen)
	}

	diskData, err := os.ReadFile(filepath.Join(env.rwDir, "proxied", "out.txt"))
	if err != nil || string(diskData) != "fetched-via-forward-proxy" {
		t.Fatalf("proxied file content mismatch: %q err=%v", string(diskData), err)
	}

	// Verify proxy_url_enc is encrypted in SQLite (no plaintext creds!) and decrypts cleanly
	var rawEnc string
	if err := env.db.Read.QueryRowContext(env.ctx, "SELECT proxy_url_enc FROM fetch_jobs WHERE id = ?", job.ID).Scan(&rawEnc); err != nil {
		t.Fatalf("query proxy_url_enc failed: %v", err)
	}
	if rawEnc == "" || strings.Contains(rawEnc, "topsecret99") || strings.Contains(rawEnc, "alice") {
		t.Fatalf("proxy_url_enc appears unencrypted or empty: %q", rawEnc)
	}
	cipherBytes, err := base64.StdEncoding.DecodeString(rawEnc)
	if err != nil {
		t.Fatalf("base64 decode proxy_url_enc failed: %v", err)
	}
	plainBytes, err := env.db.Decrypt(cipherBytes)
	if err != nil || string(plainBytes) != rawProxyWithCreds {
		t.Fatalf("decrypt proxy_url_enc mismatch: %q err=%v", string(plainBytes), err)
	}

	// Verify redirect to IMDS 169.254.169.254 is STILL blocked through proxy even when allowLoopback=true!
	jobRedir, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		URL:        targetSrv.URL + "/redirect-imds",
		MountID:    "home",
		ProxyURL:   rawProxyWithCreds,
		MaxRetries: intPtr(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, rRedir := waitJobIdle(t, svc, env.admin, jobRedir.ID)
	if rRedir.Status != RunStatusError || !strings.Contains(rRedir.Error, "SSRF") {
		t.Fatalf("expected SSRF block on proxied IMDS redirect, got %+v", rRedir)
	}
}

func TestCRUDConcurrencyIsolationJSONAndBridge(t *testing.T) {
	env := setupFetchEnv(t)

	releaseCh := make(chan struct{})
	startedCh := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			select {
			case startedCh <- struct{}{}:
			default:
			}
			<-releaseCh
			_, _ = w.Write([]byte("slow-done"))
		default:
			_, _ = w.Write([]byte("fast-ok"))
		}
	}))
	defer ts.Close()

	svc := NewWithStore(env.db, env.guard, env.tempDir, 1<<20)
	svc.allowLoopback = true

	// 1. Overlapping run prevention ("任务正在运行中")
	jobSlow, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		Name:          "Slow Job",
		URL:           ts.URL + "/slow",
		MountID:       "home",
		Dir:           "crud",
		Mode:          ModeRecurring,
		ScheduleKind:  ScheduleInterval,
		IntervalSec:   10, // clamped to 60!
		MaxRetries:    intPtr(99),
		RetryDelaySec: intPtr(0),
		RunNow:        boolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if jobSlow.IntervalSec != 60 || jobSlow.MaxRetries != 10 || jobSlow.RetryDelaySec != 1 {
		t.Fatalf("clamping failed: interval=%d retries=%d delay=%d", jobSlow.IntervalSec, jobSlow.MaxRetries, jobSlow.RetryDelaySec)
	}

	<-startedCh
	if _, err := svc.TriggerJob(env.ctx, env.admin, jobSlow.ID); !errors.Is(err, ErrJobRunning) || err.Error() != "任务正在运行中" {
		t.Fatalf("expected ErrJobRunning ('任务正在运行中'), got %v", err)
	}

	// Verify live Running=true while in flight
	jLive, err := svc.GetJob(env.ctx, env.admin, jobSlow.ID)
	if err != nil || !jLive.Running || jLive.LastStatus != RunStatusRunning {
		t.Fatalf("expected Running=true while active, got %+v err=%v", jLive, err)
	}

	close(releaseCh)
	jFinished, rFinished := waitJobIdle(t, svc, env.admin, jobSlow.ID)
	if rFinished.Status != RunStatusSuccess {
		t.Fatalf("slow job expected success, got %+v", rFinished)
	}

	// 2. Verify exact snake_case JSON keys for Job & Run
	rawJob, _ := json.Marshal(jFinished)
	var jobMap map[string]any
	_ = json.Unmarshal(rawJob, &jobMap)
	for _, key := range []string{
		"id", "user_id", "name", "url", "mount_id", "dir", "filename", "mode", "enabled",
		"schedule_kind", "interval_sec", "cron_expr", "detect_mode", "max_retries", "retry_delay_sec",
		"proxy_masked", "has_proxy", "last_status", "last_error", "last_sha256", "last_size",
		"last_path", "last_run_at", "next_run_at", "run_count", "fail_count", "running",
		"loaded", "total", "created_at", "updated_at",
	} {
		if _, ok := jobMap[key]; !ok {
			t.Fatalf("Job JSON missing key %q: %s", key, string(rawJob))
		}
	}

	rawRun, _ := json.Marshal(rFinished)
	var runMap map[string]any
	_ = json.Unmarshal(rawRun, &runMap)
	for _, key := range []string{
		"id", "job_id", "user_id", "url", "mount_id", "path", "filename", "status",
		"attempts", "size", "sha256", "error", "loaded", "total", "started_at", "finished_at",
	} {
		if _, ok := runMap[key]; !ok {
			t.Fatalf("Run JSON missing key %q: %s", key, string(rawRun))
		}
	}

	// 3. UpdateJob: schedule change, cron validation, proxy preservation & ClearProxy
	if _, err := svc.UpdateJob(env.ctx, env.admin, jobSlow.ID, UpdateJobReq{
		ScheduleKind: strPtr(ScheduleCron),
		CronExpr:     strPtr("bad cron"),
	}); !errors.Is(err, ErrInvalidSchedule) {
		t.Fatalf("invalid cron update expected ErrInvalidSchedule, got %v", err)
	}

	jUpd, err := svc.UpdateJob(env.ctx, env.admin, jobSlow.ID, UpdateJobReq{
		Name:         strPtr("Renamed Cron Job"),
		ScheduleKind: strPtr(ScheduleCron),
		CronExpr:     strPtr("*/15 * * * *"),
		ProxyURL:     strPtr("http://u:p@127.0.0.1:7890"),
	})
	if err != nil {
		t.Fatalf("UpdateJob failed: %v", err)
	}
	if jUpd.Name != "Renamed Cron Job" || jUpd.ScheduleKind != ScheduleCron || jUpd.NextRunAt <= 0 || !jUpd.HasProxy || jUpd.ProxyMasked != "http://***@127.0.0.1:7890" {
		t.Fatalf("unexpected UpdateJob result: %+v", jUpd)
	}

	// Updating another field with empty ProxyURL must NOT wipe saved proxy; ClearProxy=true MUST wipe it.
	jKeep, err := svc.UpdateJob(env.ctx, env.admin, jobSlow.ID, UpdateJobReq{
		Name:     strPtr("Keep Proxy"),
		ProxyURL: strPtr(""),
	})
	if err != nil || !jKeep.HasProxy {
		t.Fatalf("empty ProxyURL should preserve proxy, got %+v err=%v", jKeep, err)
	}
	jClr, err := svc.UpdateJob(env.ctx, env.admin, jobSlow.ID, UpdateJobReq{
		ClearProxy: boolPtr(true),
	})
	if err != nil || jClr.HasProxy || jClr.ProxyMasked != "" {
		t.Fatalf("ClearProxy=true should wipe proxy, got %+v err=%v", jClr, err)
	}

	// 4. User isolation & ListJobs filter/pagination
	bobJob, _, err := svc.CreateJob(env.ctx, env.bob, CreateJobReq{
		Name:    "Bob Task",
		URL:     ts.URL + "/bob.txt",
		MountID: "home",
		Dir:     "bob",
		Mode:    ModeOnce,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitJobIdle(t, svc, env.bob, bobJob.ID)

	if _, err := svc.GetJob(env.ctx, env.bob, jobSlow.ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("bob reading admin job expected ErrForbidden, got %v", err)
	}
	if _, err := svc.UpdateJob(env.ctx, env.bob, jobSlow.ID, UpdateJobReq{Name: strPtr("hack")}); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("bob updating admin job expected ErrForbidden, got %v", err)
	}
	if err := svc.DeleteJob(env.ctx, env.bob, jobSlow.ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("bob deleting admin job expected ErrForbidden, got %v", err)
	}
	if _, err := svc.TriggerJob(env.ctx, env.bob, jobSlow.ID); !errors.Is(err, access.ErrForbidden) {
		t.Fatalf("bob triggering admin job expected ErrForbidden, got %v", err)
	}

	bobJobs, bobTotal, _, err := svc.ListJobs(env.ctx, env.bob, ListJobsOpts{})
	if err != nil || bobTotal != 1 || len(bobJobs) != 1 || bobJobs[0].ID != bobJob.ID {
		t.Fatalf("bob ListJobs unexpected: total=%d jobs=%+v err=%v", bobTotal, bobJobs, err)
	}
	allRecurring, recTotal, _, err := svc.ListJobs(env.ctx, env.admin, ListJobsOpts{Mode: ModeRecurring, Query: "Keep"})
	if err != nil || recTotal != 1 || len(allRecurring) != 1 || allRecurring[0].ID != jobSlow.ID {
		t.Fatalf("admin filtered ListJobs unexpected: total=%d jobs=%+v err=%v", recTotal, allRecurring, err)
	}
	page1, pageTotal, hasMore, err := svc.ListJobs(env.ctx, env.admin, ListJobsOpts{Limit: 1, Offset: 0})
	if err != nil || pageTotal != 2 || len(page1) != 1 || !hasMore {
		t.Fatalf("pagination page1 unexpected: total=%d len=%d hasMore=%v err=%v", pageTotal, len(page1), hasMore, err)
	}

	// 5. Legacy Start backed by DB persists and bridges into Task ring
	tk, err := svc.Start(env.ctx, env.admin, ts.URL+"/bridged.txt", "home", "bridge", "")
	if err != nil {
		t.Fatalf("Start with DB failed: %v", err)
	}
	tkDone := waitTask(t, svc, tk.ID, env.admin.UserID, true)
	if tkDone.Status != StatusDone || tkDone.Filename != "bridged.txt" {
		t.Fatalf("bridged task unexpected: %+v", tkDone)
	}

	// 6. DeleteJob removes job & cascades runs
	if err := svc.DeleteJob(env.ctx, env.admin, jobSlow.ID); err != nil {
		t.Fatalf("DeleteJob failed: %v", err)
	}
	if _, err := svc.GetJob(env.ctx, env.admin, jobSlow.ID); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("deleted job expected ErrJobNotFound, got %v", err)
	}
}

func TestSchedulerFiresDueRecurringJobsAndSkipsDisabledUsers(t *testing.T) {
	env := setupFetchEnv(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("scheduled-payload"))
	}))
	defer ts.Close()

	svc := NewWithStore(env.db, env.guard, env.tempDir, 1<<20)
	svc.allowLoopback = true
	svc.schedulerInterval = 20 * time.Millisecond

	// Create a recurring job for admin (RunNow=false so it waits for scheduler)
	adminJob, _, err := svc.CreateJob(env.ctx, env.admin, CreateJobReq{
		Name:         "Scheduled Admin Job",
		URL:          ts.URL + "/feed.xml",
		MountID:      "home",
		Dir:          "sched",
		Filename:     "feed.xml",
		Mode:         ModeRecurring,
		Enabled:      boolPtr(true),
		ScheduleKind: ScheduleInterval,
		IntervalSec:  120,
		RunNow:       boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create a recurring job for bob, then disable bob!
	bobJob, _, err := svc.CreateJob(env.ctx, env.bob, CreateJobReq{
		Name:         "Scheduled Disabled Bob Job",
		URL:          ts.URL + "/bob.xml",
		MountID:      "home",
		Dir:          "sched-bob",
		Filename:     "bob.xml",
		Mode:         ModeRecurring,
		Enabled:      boolPtr(true),
		ScheduleKind: ScheduleInterval,
		IntervalSec:  120,
		RunNow:       boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.UpdateUser(env.ctx, env.bob.UserID, env.bob.Role, true); err != nil {
		t.Fatal(err)
	}

	// Force both jobs' next_run_at into the past so the scheduler immediately considers them due.
	past := time.Now().Unix() - 10
	if _, err := env.db.WriteExec(env.ctx, "UPDATE fetch_jobs SET next_run_at = ? WHERE id IN (?, ?)", past, adminJob.ID, bobJob.ID); err != nil {
		t.Fatal(err)
	}

	schedCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartScheduler(schedCtx)

	// Wait for adminJob to fire automatically and update next_run_at into the future
	nowBefore := time.Now().Unix()
	deadline := time.Now().Add(5 * time.Second)
	var firedJob *Job
	for time.Now().Before(deadline) {
		j, err := svc.GetJob(env.ctx, env.admin, adminJob.ID)
		if err != nil {
			t.Fatal(err)
		}
		if j.RunCount >= 1 && !j.Running && j.LastStatus == RunStatusSuccess {
			firedJob = j
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if firedJob == nil {
		t.Fatal("timed out waiting for scheduler to fire due recurring job")
	}
	if firedJob.NextRunAt <= nowBefore {
		t.Fatalf("expected next_run_at (%d) updated strictly in the future (> %d)", firedJob.NextRunAt, nowBefore)
	}

	gotBytes, err := os.ReadFile(filepath.Join(env.rwDir, "sched", "feed.xml"))
	if err != nil || string(gotBytes) != "scheduled-payload" {
		t.Fatalf("scheduled file content mismatch: %q err=%v", string(gotBytes), err)
	}

	// Disabled user's job must NOT have run!
	bobAfter, err := svc.GetJob(env.ctx, env.admin, bobJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bobAfter.RunCount != 0 || bobAfter.LastStatus != "" {
		t.Fatalf("disabled user job must be skipped, got %+v", bobAfter)
	}
	if _, err := os.Stat(filepath.Join(env.rwDir, "sched-bob", "bob.xml")); !os.IsNotExist(err) {
		t.Fatalf("disabled user job must not write file, stat err=%v", err)
	}

	cancel()
}
