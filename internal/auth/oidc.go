package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

type OIDCManager struct {
	authSvc *Service
	db      *store.DB
	baseCfg config.OIDCConfig

	mu       sync.Mutex
	provider *oidc.Provider
	oauthCfg oauth2.Config
	verifier *oidc.IDTokenVerifier
	issuer   string
}

func NewOIDCManager(authSvc *Service, db *store.DB, baseCfg config.OIDCConfig) *OIDCManager {
	return &OIDCManager{
		authSvc: authSvc,
		db:      db,
		baseCfg: baseCfg,
	}
}

func (m *OIDCManager) effectiveConfig(ctx context.Context) config.OIDCConfig {
	cfg := m.baseCfg
	settings, err := m.db.GetAllSettings(ctx)
	if err != nil {
		return cfg
	}
	if v, ok := settings["oidc.enabled"]; ok {
		cfg.Enabled = v == "true" || v == "1"
	}
	if v := settings["oidc.issuer"]; v != "" {
		cfg.Issuer = v
	}
	if v := settings["oidc.client_id"]; v != "" {
		cfg.ClientID = v
	}
	if v := settings["oidc.client_secret"]; v != "" {
		cfg.ClientSecret = v
	}
	if v := settings["oidc.redirect_url"]; v != "" {
		cfg.RedirectURL = v
	}
	if v, ok := settings["oidc.auto_register"]; ok {
		cfg.AutoRegister = v == "true" || v == "1"
	}
	if v := settings["oidc.display_name"]; v != "" {
		cfg.DisplayName = v
	}
	return cfg
}

func (m *OIDCManager) PublicStatus(ctx context.Context) map[string]any {
	cfg := m.effectiveConfig(ctx)
	return map[string]any{
		"enabled":      cfg.Enabled && cfg.Issuer != "" && cfg.ClientID != "",
		"display_name": cfg.DisplayName,
	}
}

func (m *OIDCManager) ensureProvider(ctx context.Context, cfg config.OIDCConfig) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	if !cfg.Enabled || cfg.Issuer == "" || cfg.ClientID == "" {
		return nil, nil, errors.New("OIDC is not configured")
	}
	m.mu.Lock()
	if m.provider != nil &&
		m.issuer == cfg.Issuer &&
		m.oauthCfg.ClientID == cfg.ClientID &&
		m.oauthCfg.ClientSecret == cfg.ClientSecret &&
		m.oauthCfg.RedirectURL == cfg.RedirectURL {
		c := m.oauthCfg
		v := m.verifier
		m.mu.Unlock()
		return &c, v, nil
	}
	prov := m.provider
	sameIssuer := prov != nil && m.issuer == cfg.Issuer
	m.mu.Unlock()

	if !sameIssuer {
		var err error
		prov, err = oidc.NewProvider(ctx, cfg.Issuer)
		if err != nil {
			return nil, nil, err
		}
	}

	oc := oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURL,
		Endpoint:     prov.Endpoint(),
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
	verifier := prov.Verifier(&oidc.Config{ClientID: cfg.ClientID})

	m.mu.Lock()
	m.provider = prov
	m.issuer = cfg.Issuer
	m.oauthCfg = oc
	m.verifier = verifier
	m.mu.Unlock()

	c := oc
	return &c, verifier, nil
}

func randURLSafe(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (m *OIDCManager) HandleLogin(w http.ResponseWriter, r *http.Request) {
	cfg := m.effectiveConfig(r.Context())
	if cfg.RedirectURL == "" {
		scheme := "http"
		if isHTTPS(r) {
			scheme = "https"
		}
		cfg.RedirectURL = scheme + "://" + r.Host + "/api/auth/oidc/callback"
	}
	oc, _, err := m.ensureProvider(r.Context(), cfg)
	if err != nil {
		http.Error(w, "OIDC unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return
	}

	state := randURLSafe(24)
	verifier := randURLSafe(32)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	http.SetCookie(w, &http.Cookie{
		Name:     "cubby_oidc_state",
		Value:    state + "." + verifier,
		Path:     "/api/auth/oidc/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})

	url := oc.AuthCodeURL(state,
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)
	http.Redirect(w, r, url, http.StatusFound)
}

func (m *OIDCManager) HandleCallback(w http.ResponseWriter, r *http.Request) {
	cfg := m.effectiveConfig(r.Context())
	if cfg.RedirectURL == "" {
		scheme := "http"
		if isHTTPS(r) {
			scheme = "https"
		}
		cfg.RedirectURL = scheme + "://" + r.Host + "/api/auth/oidc/callback"
	}
	oc, verifier, err := m.ensureProvider(r.Context(), cfg)
	if err != nil {
		http.Error(w, "OIDC unavailable", http.StatusServiceUnavailable)
		return
	}

	c, err := r.Cookie("cubby_oidc_state")
	if err != nil {
		http.Error(w, "missing OIDC state cookie", http.StatusBadRequest)
		return
	}
	wantState, pkceVerifier, ok := strings.Cut(c.Value, ".")
	if !ok || r.URL.Query().Get("state") != wantState {
		http.Error(w, "invalid OIDC state", http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "missing OIDC code", http.StatusBadRequest)
		return
	}

	tok, err := oc.Exchange(r.Context(), code, oauth2.SetAuthURLParam("code_verifier", pkceVerifier))
	if err != nil {
		http.Error(w, "OIDC token exchange failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		http.Error(w, "missing id_token", http.StatusBadGateway)
		return
	}
	idTok, err := verifier.Verify(r.Context(), rawID)
	if err != nil {
		http.Error(w, "invalid id_token: "+err.Error(), http.StatusUnauthorized)
		return
	}
	var claims struct {
		Sub               string `json:"sub"`
		PreferredUsername string `json:"preferred_username"`
		Email             string `json:"email"`
		Name              string `json:"name"`
	}
	_ = idTok.Claims(&claims)
	if claims.Sub == "" {
		http.Error(w, "OIDC subject empty", http.StatusUnauthorized)
		return
	}

	u, err := m.db.GetUserByOIDCSub(r.Context(), claims.Sub)
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	if u == nil {
		if !cfg.AutoRegister {
			http.Error(w, "OIDC user not linked and auto-registration disabled", http.StatusForbidden)
			return
		}
		uname := strings.TrimSpace(claims.PreferredUsername)
		if uname == "" {
			uname, _, _ = strings.Cut(claims.Email, "@")
			uname = strings.TrimSpace(uname)
		}
		if uname == "" {
			uname = "user_" + claims.Sub[:min(8, len(claims.Sub))]
		}
		if len(uname) > 56 {
			uname = uname[:56]
		}
		u, err = m.autoRegisterUser(r.Context(), uname, claims.Sub)
		if err != nil {
			http.Error(w, "create OIDC user failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		m.authSvc.ClearSetupToken()
	}
	if u.Disabled {
		http.Error(w, "user disabled", http.StatusForbidden)
		return
	}

	sessTok, exp, err := m.authSvc.CreateSession(r.Context(), u, ClientIP(r), r.UserAgent())
	if err != nil {
		http.Error(w, "session error", http.StatusInternalServerError)
		return
	}
	SetSessionCookie(w, r, sessTok, exp)
	http.SetCookie(w, &http.Cookie{
		Name:     "cubby_oidc_state",
		Value:    "",
		Path:     "/api/auth/oidc/",
		MaxAge:   -1,
		HttpOnly: true,
		Expires:  time.Unix(0, 0),
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

func (m *OIDCManager) autoRegisterUser(ctx context.Context, baseName, sub string) (*store.User, error) {
	m.authSvc.setupMu.Lock()
	defer m.authSvc.setupMu.Unlock()

	if existing, err := m.db.GetUserByOIDCSub(ctx, sub); err == nil && existing != nil {
		return existing, nil
	}

	role := "user"
	if cnt, err := m.db.CountUsers(ctx); err == nil && cnt == 0 {
		role = "admin"
	}

	candidate := baseName
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			candidate = baseName + "_" + randomHex(3)
		}
		u, err := m.db.CreateUser(ctx, candidate, "", role, sub)
		if err == nil {
			return u, nil
		}
		lastErr = err
		if existingSub, serr := m.db.GetUserByOIDCSub(ctx, sub); serr == nil && existingSub != nil {
			return existingSub, nil
		}
		if existingName, gerr := m.db.GetUserByUsername(ctx, candidate); gerr == nil && existingName != nil {
			continue
		}
		if !strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, err
		}
	}
	return nil, lastErr
}
