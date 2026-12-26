package auth

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/fipot/cubby/internal/store"
)

const (
	SessionCookieName = "cubby_session"
	SessionTTL        = 7 * 24 * time.Hour
	sessionCacheMax   = 1024
	basicCacheMax     = 256
	basicCacheTTL     = 5 * time.Minute
)

type cachedSession struct {
	key       string
	user      *store.User
	expiresAt int64
}

type cachedBasic struct {
	key       [32]byte
	expiresAt int64
}

var (
	ErrRateLimited = errors.New("auth: too many login attempts")
	ErrBanned      = errors.New("auth: IP temporarily banned")
)

type Service struct {
	db *store.DB

	setupMu    sync.Mutex
	mu         sync.Mutex
	setupToken string
	sessItems  map[string]*list.Element
	sessLRU    *list.List
	basicItems map[[32]byte]*list.Element
	basicLRU   *list.List
	hmacKey    []byte

	LoginLimiter  *IPRateLimiter
	PickupLimiter *IPRateLimiter
}

func NewService(ctx context.Context, db *store.DB) (*Service, error) {
	// Derive an HMAC key via DB Encrypt on a fixed label or generate a per-instance/persisted key in settings.
	hmacKey, err := loadOrCreateHMACKey(ctx, db)
	if err != nil {
		return nil, err
	}
	s := &Service{
		db:         db,
		sessItems:  make(map[string]*list.Element, 64),
		sessLRU:    list.New(),
		basicItems: make(map[[32]byte]*list.Element, 32),
		basicLRU:   list.New(),
		hmacKey:    hmacKey,
		// Login: 10/min per IP (burst 15), 200/min global
		LoginLimiter: NewIPRateLimiter(rate.Every(6*time.Second), 15, rate.Every(300*time.Millisecond), 200),
		// Pickup code: 5/min per IP (burst 10), 100/min global, 10 fails/10m => 1h ban
		PickupLimiter: NewIPRateLimiter(rate.Every(12*time.Second), 10, rate.Every(600*time.Millisecond), 100),
	}
	n, err := db.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		s.setupToken = randomHex(24)
	}
	return s, nil
}

func loadOrCreateHMACKey(ctx context.Context, db *store.DB) ([]byte, error) {
	settings, err := db.GetAllSettings(ctx)
	if err != nil {
		return nil, err
	}
	if encHex, ok := settings["hmac_key_enc"]; ok && encHex != "" {
		raw, err := hex.DecodeString(encHex)
		if err == nil {
			if key, err := db.Decrypt(raw); err == nil && len(key) == 32 {
				return key, nil
			}
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	enc, err := db.Encrypt(key)
	if err != nil {
		return nil, err
	}
	if err := db.SetSetting(ctx, "hmac_key_enc", hex.EncodeToString(enc)); err != nil {
		return nil, err
	}
	return key, nil
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Service) SetupToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupToken
}

func (s *Service) ClearSetupToken() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setupToken = ""
}

func (s *Service) NeedsSetup(ctx context.Context) bool {
	n, err := s.db.CountUsers(ctx)
	return err == nil && n == 0
}

func (s *Service) CompleteSetup(ctx context.Context, token, username, password string) (*store.User, error) {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()

	s.mu.Lock()
	wantToken := s.setupToken
	s.mu.Unlock()

	n, err := s.db.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, errors.New("already initialized")
	}
	if wantToken != "" && token != "" && !hmac.Equal([]byte(token), []byte(wantToken)) {
		return nil, errors.New("invalid setup token")
	}
	// If setupToken exists, require it unless explicitly empty (tests).
	if wantToken != "" && token == "" {
		return nil, errors.New("setup token required")
	}
	username = strings.TrimSpace(username)
	if len(username) < 2 || len(username) > 64 {
		return nil, errors.New("username must be 2-64 characters")
	}
	if len(password) < 6 {
		return nil, errors.New("password must be at least 6 characters")
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	u, err := s.db.CreateUser(ctx, username, hash, "admin", "")
	if err != nil {
		return nil, err
	}
	s.ClearSetupToken()
	return u, nil
}

// AuthenticateBasic verifies username/password for Basic Auth callers (such as WebDAV).
// Valid credentials already in the short-TTL verified cache bypass LoginLimiter; cache misses
// enforce LoginLimiter (Allow / RecordFailure / RecordSuccess) before running Argon2id.
func (s *Service) AuthenticateBasic(ctx context.Context, username, password, ip string) (*store.User, error) {
	u, err := s.db.GetUserByUsername(ctx, strings.TrimSpace(username))
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	var cacheKey [32]byte
	canCache := u != nil && !u.Disabled && u.PasswordHash != ""
	if canCache {
		mac := hmac.New(sha256.New, s.hmacKey)
		mac.Write([]byte(u.Username))
		mac.Write([]byte{0})
		mac.Write([]byte(password))
		mac.Write([]byte{0})
		mac.Write([]byte(u.PasswordHash))
		copy(cacheKey[:], mac.Sum(nil))
		if s.basicCacheHit(cacheKey, now) {
			return u, nil
		}
	}
	if s.LoginLimiter != nil {
		allowed, banned := s.LoginLimiter.Allow(ip)
		if !allowed {
			if banned {
				return nil, ErrBanned
			}
			return nil, ErrRateLimited
		}
	}
	if !canCache || !VerifyPassword(password, u.PasswordHash) {
		if s.LoginLimiter != nil {
			s.LoginLimiter.RecordFailure(ip)
		}
		return nil, errors.New("invalid credentials")
	}
	if s.LoginLimiter != nil {
		s.LoginLimiter.RecordSuccess(ip)
	}
	s.basicCachePut(cacheKey, now+int64(basicCacheTTL.Seconds()))
	return u, nil
}

func (s *Service) AuthenticatePassword(ctx context.Context, username, password string) (*store.User, error) {
	u, err := s.db.GetUserByUsername(ctx, strings.TrimSpace(username))
	if err != nil {
		return nil, err
	}
	if u == nil || u.Disabled || u.PasswordHash == "" {
		return nil, errors.New("invalid credentials")
	}
	// Check short-TTL verified credential cache (prevents repeated 19 MiB Argon2id spikes on WebDAV Basic Auth)
	mac := hmac.New(sha256.New, s.hmacKey)
	mac.Write([]byte(u.Username))
	mac.Write([]byte{0})
	mac.Write([]byte(password))
	mac.Write([]byte{0})
	mac.Write([]byte(u.PasswordHash))
	var cacheKey [32]byte
	copy(cacheKey[:], mac.Sum(nil))

	now := time.Now().Unix()
	if s.basicCacheHit(cacheKey, now) {
		return u, nil
	}
	if !VerifyPassword(password, u.PasswordHash) {
		return nil, errors.New("invalid credentials")
	}
	s.basicCachePut(cacheKey, now+int64(basicCacheTTL.Seconds()))
	return u, nil
}

func (s *Service) basicCacheHit(key [32]byte, now int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.basicItems[key]
	if !ok {
		return false
	}
	cb := el.Value.(*cachedBasic)
	if cb.expiresAt <= now {
		s.basicLRU.Remove(el)
		delete(s.basicItems, key)
		return false
	}
	s.basicLRU.MoveToFront(el)
	return true
}

func (s *Service) basicCachePut(key [32]byte, exp int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.basicItems[key]; ok {
		el.Value.(*cachedBasic).expiresAt = exp
		s.basicLRU.MoveToFront(el)
		return
	}
	if s.basicLRU.Len() >= basicCacheMax {
		if oldest := s.basicLRU.Back(); oldest != nil {
			delete(s.basicItems, oldest.Value.(*cachedBasic).key)
			s.basicLRU.Remove(oldest)
		}
	}
	s.basicItems[key] = s.basicLRU.PushFront(&cachedBasic{key: key, expiresAt: exp})
}

func (s *Service) CreateSession(ctx context.Context, u *store.User, ip, ua string) (string, time.Time, error) {
	rawToken := randomHex(32)
	sum := sha256.Sum256([]byte(rawToken))
	exp := time.Now().Add(SessionTTL)
	if err := s.db.CreateSession(ctx, sum[:], u.ID, exp.Unix(), ip, ua); err != nil {
		return "", time.Time{}, err
	}
	s.cachePut(hex.EncodeToString(sum[:]), u, exp.Unix())
	return rawToken, exp, nil
}

func (s *Service) ValidateSession(ctx context.Context, rawToken string) (*store.User, error) {
	if rawToken == "" {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(rawToken))
	cacheKey := hex.EncodeToString(sum[:])
	now := time.Now().Unix()

	if u, ok := s.cacheGet(cacheKey, now); ok {
		return u, nil
	}
	uid, exp, found, err := s.db.GetSession(ctx, sum[:])
	if err != nil || !found {
		return nil, err
	}
	if exp <= now {
		_ = s.db.DeleteSession(ctx, sum[:])
		return nil, nil
	}
	u, err := s.db.GetUserByID(ctx, uid)
	if err != nil || u == nil || u.Disabled {
		return nil, err
	}
	s.cachePut(cacheKey, u, exp)
	return u, nil
}

func (s *Service) RevokeSession(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(rawToken))
	s.cacheDelete(hex.EncodeToString(sum[:]))
	return s.db.DeleteSession(ctx, sum[:])
}

func (s *Service) InvalidateUserCache(userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, el := range s.sessItems {
		cs := el.Value.(*cachedSession)
		if cs.user != nil && cs.user.ID == userID {
			s.sessLRU.Remove(el)
			delete(s.sessItems, k)
		}
	}
}

func (s *Service) cacheGet(key string, now int64) (*store.User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.sessItems[key]
	if !ok {
		return nil, false
	}
	cs := el.Value.(*cachedSession)
	if cs.expiresAt <= now {
		s.sessLRU.Remove(el)
		delete(s.sessItems, key)
		return nil, false
	}
	s.sessLRU.MoveToFront(el)
	return cs.user, true
}

func (s *Service) cachePut(key string, u *store.User, expiresAt int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.sessItems[key]; ok {
		cs := el.Value.(*cachedSession)
		cs.user = u
		cs.expiresAt = expiresAt
		s.sessLRU.MoveToFront(el)
		return
	}
	if s.sessLRU.Len() >= sessionCacheMax {
		oldest := s.sessLRU.Back()
		if oldest != nil {
			cs := oldest.Value.(*cachedSession)
			delete(s.sessItems, cs.key)
			s.sessLRU.Remove(oldest)
		}
	}
	el := s.sessLRU.PushFront(&cachedSession{key: key, user: u, expiresAt: expiresAt})
	s.sessItems[key] = el
}

func (s *Service) cacheDelete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.sessItems[key]; ok {
		s.sessLRU.Remove(el)
		delete(s.sessItems, key)
	}
}

// --- API Tokens ---

func (s *Service) CreateAPIToken(ctx context.Context, userID int64, name string, scopes []string) (plainToken string, rec *store.APIToken, err error) {
	plain := "cby_" + randomHex(24)
	sum := sha256.Sum256([]byte(plain))
	scopeStr := strings.Join(scopes, " ")
	rec, err = s.db.CreateAPIToken(ctx, userID, name, sum[:], scopeStr)
	if err != nil {
		return "", nil, err
	}
	return plain, rec, nil
}

func (s *Service) ValidateAPIToken(ctx context.Context, plain string) (*store.User, []string, error) {
	if !strings.HasPrefix(plain, "cby_") {
		return nil, nil, nil
	}
	sum := sha256.Sum256([]byte(plain))
	tok, err := s.db.LookupAPIToken(ctx, sum[:])
	if err != nil || tok == nil {
		return nil, nil, err
	}
	u, err := s.db.GetUserByID(ctx, tok.UserID)
	if err != nil || u == nil || u.Disabled {
		return nil, nil, err
	}
	s.db.TouchAPIToken(ctx, tok.ID)
	scopes := strings.Fields(tok.Scopes)
	return u, scopes, nil
}

// --- Cookie & Unlock Token Helpers ---

func SetSessionCookie(w http.ResponseWriter, r *http.Request, token string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

func ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// SignShareUnlock creates an HMAC-signed proof that shareID was unlocked with its password.
func (s *Service) SignShareUnlock(shareID string) string {
	mac := hmac.New(sha256.New, s.hmacKey)
	mac.Write([]byte("share-unlock:" + shareID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) VerifyShareUnlock(shareID, sig string) bool {
	if shareID == "" || sig == "" {
		return false
	}
	want := s.SignShareUnlock(shareID)
	return hmac.Equal([]byte(want), []byte(sig))
}

func ShareUnlockCookieName(shareID string) string {
	return "cubby_unlock_" + shareID
}

func SetShareUnlockCookie(w http.ResponseWriter, r *http.Request, shareID, sig string) {
	http.SetCookie(w, &http.Cookie{
		Name:     ShareUnlockCookieName(shareID),
		Value:    sig,
		Path:     "/",
		MaxAge:   int((12 * time.Hour).Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

// VerifyCSRF checks that cookie-authenticated mutating requests carry X-Cubby: 1.
func VerifyCSRF(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return r.Header.Get("X-Cubby") == "1"
}
