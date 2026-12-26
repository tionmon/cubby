package httpapi

import (
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/store"
)

// --- Admin Users ---

func (s *Server) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	users, err := s.db.ListUsers(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.Username = strings.TrimSpace(body.Username)
	if len(body.Username) < 2 || len(body.Password) < 6 {
		writeError(w, http.StatusBadRequest, "用户名至少 2 位，密码至少 6 位")
		return
	}
	if body.Role != "admin" {
		body.Role = "user"
	}
	hash, err := auth.HashPassword(body.Password)
	if err != nil {
		writeErr(w, err)
		return
	}
	u, err := s.db.CreateUser(r.Context(), body.Username, hash, body.Role, "")
	if err != nil {
		writeError(w, http.StatusConflict, "创建用户失败（用户名可能已存在）")
		return
	}
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.user_create", u.Username)
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
		Password *string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.Password != nil && *body.Password != "" && len(*body.Password) < 6 {
		writeError(w, http.StatusBadRequest, "密码至少 6 位")
		return
	}
	u, err := s.db.GetUserByID(r.Context(), id)
	if err != nil || u == nil {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	role := u.Role
	if body.Role != nil && (*body.Role == "admin" || *body.Role == "user") {
		role = *body.Role
	}
	disabled := u.Disabled
	if body.Disabled != nil {
		disabled = *body.Disabled
	}
	if err := s.db.UpdateUser(r.Context(), id, role, disabled); err != nil {
		writeErr(w, err)
		return
	}
	passwordChanged := false
	if body.Password != nil && *body.Password != "" {
		hash, err := auth.HashPassword(*body.Password)
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := s.db.UpdateUserPassword(r.Context(), id, hash); err != nil {
			writeErr(w, err)
			return
		}
		passwordChanged = true
	}
	if passwordChanged || disabled {
		if err := s.db.DeleteUserSessions(r.Context(), id); err != nil {
			writeErr(w, err)
			return
		}
	}
	s.authSvc.InvalidateUserCache(id)
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.user_update", u.Username)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if id == p.UserID {
		writeError(w, http.StatusBadRequest, "不能删除当前登录的管理员账号")
		return
	}
	if err := s.db.DeleteUser(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	s.authSvc.InvalidateUserCache(id)
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.user_delete", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Admin Mounts ---

func (s *Server) handleAdminListMounts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mounts": s.guard.ListAllMountsAdmin()})
}

func (s *Server) handleAdminTestMount(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var body struct {
		Driver string            `json:"driver"`
		Direct bool              `json:"direct"`
		Config map[string]string `json:"config"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := access.TestMountConfig(r.Context(), body.Driver, body.Direct, body.Config); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminSaveMount(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var body store.MountRecord
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	body.ID = strings.ToLower(strings.TrimSpace(body.ID))
	if body.ID == "" || body.ID == access.ManagedMountID {
		writeError(w, http.StatusBadRequest, "invalid mount id")
		return
	}
	if body.Driver != "local" && body.Driver != "s3" && body.Driver != "webdav" {
		writeError(w, http.StatusBadRequest, "driver must be local, s3, or webdav")
		return
	}
	if body.Name == "" {
		body.Name = body.ID
	}
	// Preserve existing secret fields if masked placeholder submitted during edit
	if existingList, err := s.db.ListMounts(r.Context()); err == nil {
		for _, ex := range existingList {
			if ex.ID == body.ID {
				for k, v := range body.Config {
					if v == "••••••••" {
						body.Config[k] = ex.Config[k]
					}
				}
			}
		}
	}
	body.Source = "db"
	if err := s.db.SaveMount(r.Context(), body); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.guard.ReloadMounts(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.mount_save", body.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminMountCORS(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	mountID := r.PathValue("id")
	h, _, err := s.guard.ForUser(r.Context(), p, mountID, "", access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	corsOK, detail := h.CheckCORS(r.Context())
	sample := `[{"AllowedOrigins":["https://your-cubby-domain"],"AllowedMethods":["GET","PUT","HEAD"],"AllowedHeaders":["*"],"ExposeHeaders":["ETag"],"MaxAgeSeconds":3600}]`
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     corsOK,
		"detail": detail,
		"sample": sample,
	})
}

func (s *Server) handleAdminDeleteMount(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.db.DeleteMount(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	_ = s.guard.ReloadMounts(r.Context())
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.mount_delete", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Admin ACL ---

func (s *Server) handleAdminListACL(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rules, err := s.db.ListACL(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	if rules == nil {
		rules = []store.ACLRule{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (s *Server) handleAdminCreateACL(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var body struct {
		UserID     *int64 `json:"user_id"`
		MountID    string `json:"mount_id"`
		PathPrefix string `json:"path_prefix"`
		Perm       uint8  `json:"perm"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.MountID == "" {
		writeError(w, http.StatusBadRequest, "mount_id required")
		return
	}
	if body.PathPrefix == "" {
		body.PathPrefix = "/"
	}
	if !strings.HasPrefix(body.PathPrefix, "/") {
		body.PathPrefix = "/" + body.PathPrefix
	}
	id, err := s.db.CreateACL(r.Context(), body.UserID, body.MountID, body.PathPrefix, body.Perm)
	if err != nil {
		writeErr(w, err)
		return
	}
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.acl_create", body.MountID+body.PathPrefix)
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (s *Server) handleAdminDeleteACL(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.db.DeleteACL(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.acl_delete", strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Admin Settings / Metrics / Audit ---

func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	dbSettings, _ := s.db.GetAllSettings(r.Context())
	// Never expose internal hmac_key_enc
	delete(dbSettings, "hmac_key_enc")
	if v, ok := dbSettings["oidc.client_secret"]; ok && v != "" {
		dbSettings["oidc.client_secret"] = "••••••••"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"guest":    s.shareSvc.GuestPolicy(r.Context()),
		"settings": dbSettings,
	})
}

func (s *Server) handleAdminPutSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var body map[string]string
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	allowedKeys := map[string]bool{
		"guest.upload_enabled":     true,
		"guest.max_file_size":      true,
		"guest.max_expire_seconds": true,
		"guest.quota":              true,
		"oidc.enabled":             true,
		"oidc.issuer":              true,
		"oidc.client_id":           true,
		"oidc.client_secret":       true,
		"oidc.redirect_url":        true,
		"oidc.auto_register":       true,
		"oidc.display_name":        true,
	}
	for k, v := range body {
		if !allowedKeys[k] {
			continue
		}
		if k == "oidc.client_secret" && v == "••••••••" {
			continue
		}
		_ = s.db.SetSetting(r.Context(), k, v)
	}
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "admin.settings_update", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminMetrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	activeUp := int64(0)
	if s.tusSvc != nil {
		activeUp = s.tusSvc.ActiveTransfers.Load()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rss_bytes":        readProcessRSSBytes(),
		"go_heap_alloc":    ms.HeapAlloc,
		"go_heap_inuse":    ms.HeapInuse,
		"go_sys":           ms.Sys,
		"num_gc":           ms.NumGC,
		"goroutines":       runtime.NumGoroutine(),
		"active_uploads":   activeUp,
		"active_downloads": s.activeDownloads.Load(),
		"db_pool":          s.db.Stats(),
		"uptime_seconds":   int64(time.Since(s.startedAt).Seconds()),
		"go_version":       runtime.Version(),
		"version":          s.version,
	})
}

func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	beforeID, _ := strconv.ParseInt(q.Get("before_id"), 10, 64)
	entries, nextCursor, hasMore, err := s.db.ListAuditPaged(r.Context(), store.AuditListOpts{
		BeforeID: beforeID,
		Action:   q.Get("action"),
		Query:    q.Get("q"),
		Limit:    limit,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if entries == nil {
		entries = []store.AuditEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"audit":       entries,
		"next_cursor": nextCursor,
		"has_more":    hasMore,
	})
}
