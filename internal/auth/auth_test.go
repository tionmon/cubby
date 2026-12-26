package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

func TestPasswordArgon2id(t *testing.T) {
	h, err := HashPassword("s3cr3t-pass!")
	if err != nil {
		t.Fatal(err)
	}
	if !IsHashedPassword(h) {
		t.Fatalf("expected argon2id prefix, got %s", h)
	}
	if !VerifyPassword("s3cr3t-pass!", h) {
		t.Fatal("expected valid password to verify")
	}
	if VerifyPassword("wrong", h) {
		t.Fatal("expected wrong password to fail")
	}
}

func TestSessionTokenAndRateLimiter(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "cubby.db"), filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	svc, err := NewService(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.NeedsSetup(ctx) {
		t.Fatal("expected NeedsSetup=true")
	}
	tok := svc.SetupToken()
	if tok == "" {
		t.Fatal("expected non-empty setup token")
	}
	u, err := svc.CompleteSetup(ctx, tok, "admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if svc.NeedsSetup(ctx) {
		t.Fatal("expected NeedsSetup=false after setup")
	}

	sessTok, _, err := svc.CreateSession(ctx, u, "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	gotU, err := svc.ValidateSession(ctx, sessTok)
	if err != nil || gotU == nil || gotU.ID != u.ID {
		t.Fatalf("session validate failed: %+v %v", gotU, err)
	}
	if err := svc.RevokeSession(ctx, sessTok); err != nil {
		t.Fatal(err)
	}
	if gotU2, _ := svc.ValidateSession(ctx, sessTok); gotU2 != nil {
		t.Fatal("expected revoked session to fail")
	}

	// API token
	plain, _, err := svc.CreateAPIToken(ctx, u.ID, "cli", []string{"files:read", "mcp"})
	if err != nil {
		t.Fatal(err)
	}
	tu, scopes, err := svc.ValidateAPIToken(ctx, plain)
	if err != nil || tu == nil || len(scopes) != 2 {
		t.Fatalf("api token validate failed: %+v %v %v", tu, scopes, err)
	}

	// Share unlock HMAC
	sig := svc.SignShareUnlock("share-1")
	if !svc.VerifyShareUnlock("share-1", sig) || svc.VerifyShareUnlock("share-2", sig) {
		t.Fatal("share unlock HMAC check failed")
	}

	// Rate limiter & 10-fail IP ban
	rl := NewIPRateLimiter(rate.Every(time.Second), 2, rate.Every(time.Millisecond), 100)
	now := time.Now()
	rl.nowFn = func() time.Time { return now }
	if ok, _ := rl.Allow("1.2.3.4"); !ok {
		t.Fatal("first request should be allowed")
	}
	for i := 0; i < 9; i++ {
		if rl.RecordFailure("1.2.3.4") {
			t.Fatalf("should not ban before 10 failures (at %d)", i+1)
		}
	}
	if !rl.RecordFailure("1.2.3.4") {
		t.Fatal("10th failure must trigger ban")
	}
	if ok, banned := rl.Allow("1.2.3.4"); ok || !banned {
		t.Fatalf("expected banned=true, got ok=%v banned=%v", ok, banned)
	}
	now = now.Add(61 * time.Minute)
	if ok, banned := rl.Allow("1.2.3.4"); !ok || banned {
		t.Fatalf("expected unbanned after 1h, got ok=%v banned=%v", ok, banned)
	}
}

func TestClientIPAndPerIPBeforeGlobalRateLimit(t *testing.T) {
	// 1. ClientIP behind localhost proxy prefers X-Real-IP, else rightmost valid non-loopback XFF
	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	req1.RemoteAddr = "127.0.0.1:54321"
	req1.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.5, 127.0.0.1")
	if got := ClientIP(req1); got != "203.0.113.5" {
		t.Fatalf("ClientIP XFF = %q, want 203.0.113.5", got)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "127.0.0.1:54321"
	req2.Header.Set("X-Real-IP", "198.51.100.7")
	req2.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.5")
	if got := ClientIP(req2); got != "198.51.100.7" {
		t.Fatalf("ClientIP X-Real-IP = %q, want 198.51.100.7", got)
	}

	// Non-loopback RemoteAddr MUST ignore spoofed proxy headers
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.RemoteAddr = "203.0.113.9:9999"
	req3.Header.Set("X-Real-IP", "1.2.3.4")
	req3.Header.Set("X-Forwarded-For", "5.6.7.8")
	if got := ClientIP(req3); got != "203.0.113.9" {
		t.Fatalf("ClientIP direct = %q, want 203.0.113.9", got)
	}

	// 2. Per-IP limit checked BEFORE global bucket: abusive IP cannot starve other IPs
	rl := NewIPRateLimiter(rate.Every(time.Hour), 1, rate.Every(time.Hour), 2)
	fixedNow := time.Now()
	rl.nowFn = func() time.Time { return fixedNow }
	if ok, _ := rl.Allow("10.0.0.1"); !ok {
		t.Fatal("first attempt from attacker should succeed")
	}
	// Spam 10 more times from attacker: must fail per-IP WITHOUT consuming remaining global token!
	for i := 0; i < 10; i++ {
		if ok, _ := rl.Allow("10.0.0.1"); ok {
			t.Fatal("attacker should be per-IP rate limited")
		}
	}
	// Legitimate user must still get the 2nd global token!
	if ok, _ := rl.Allow("10.0.0.2"); !ok {
		t.Fatal("legitimate IP was starved by rate-limited attacker consuming global tokens")
	}
}

func TestCompleteSetupConcurrency(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "cubby.db"), filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	svc, err := NewService(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	tok := svc.SetupToken()

	var okCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := svc.CompleteSetup(ctx, tok, "admin"+string(rune('a'+idx)), "password123"); err == nil {
				okCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("expected exactly 1 CompleteSetup success, got %d", okCount.Load())
	}
	cnt, _ := db.CountUsers(ctx)
	if cnt != 1 {
		t.Fatalf("expected 1 admin user in DB, got %d", cnt)
	}
}

func TestOIDCProviderSecretCacheAndAutoRegisterCollision(t *testing.T) {
	var discoveryHits atomic.Int32
	var oidcSrv *httptest.Server
	oidcSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/openid-configuration" {
			discoveryHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 oidcSrv.URL,
				"authorization_endpoint": oidcSrv.URL + "/auth",
				"token_endpoint":         oidcSrv.URL + "/token",
				"jwks_uri":               oidcSrv.URL + "/jwks",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer oidcSrv.Close()

	dir := t.TempDir()
	db, _ := store.Open(filepath.Join(dir, "cubby.db"), filepath.Join(dir, "secret.key"))
	defer db.Close()
	ctx := context.Background()
	authSvc, _ := NewService(ctx, db)

	mgr := NewOIDCManager(authSvc, db, config.OIDCConfig{
		Enabled:      true,
		Issuer:       oidcSrv.URL,
		ClientID:     "cid",
		ClientSecret: "secret-1",
		RedirectURL:  "http://localhost/cb",
		AutoRegister: true,
	})

	oc1, _, err := mgr.ensureProvider(ctx, mgr.baseCfg)
	if err != nil || oc1.ClientSecret != "secret-1" {
		t.Fatalf("ensureProvider 1 failed: %+v %v", oc1, err)
	}
	cfg2 := mgr.baseCfg
	cfg2.ClientSecret = "secret-2"
	oc2, _, err := mgr.ensureProvider(ctx, cfg2)
	if err != nil || oc2.ClientSecret != "secret-2" {
		t.Fatalf("ensureProvider did not refresh ClientSecret: got %q err=%v", oc2.ClientSecret, err)
	}

	// AutoRegister username collision appends random suffix instead of failing!
	_, err = db.CreateUser(ctx, "alice", "hash", "user", "")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := mgr.autoRegisterUser(ctx, "alice", "oidc-sub-alice-2")
	if err != nil {
		t.Fatalf("autoRegisterUser failed on username collision: %v", err)
	}
	if u2.Username == "alice" || !strings.HasPrefix(u2.Username, "alice_") {
		t.Fatalf("expected suffixed username alice_*, got %q", u2.Username)
	}
}
