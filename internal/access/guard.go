package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

var (
	ErrUnauthenticated = errors.New("access: unauthenticated")
	ErrForbidden       = errors.New("access: forbidden")
	ErrMountNotFound   = errors.New("access: mount not found")
	ErrShareNotFound   = errors.New("access: share not found")
	ErrShareExpired    = errors.New("access: share expired or exhausted")
	ErrShareLocked     = errors.New("access: share password required")
	ErrReadOnly        = errors.New("access: mount is read-only")
)

const ManagedMountID = "store"

// Principal identifies the caller making a request.
type Principal struct {
	UserID      int64
	Username    string
	Role        string // "admin" | "user" | ""
	ShareID     string
	Scopes      []string // non-empty when authenticated by API token
	IP          string
	IsAnonymous bool
}

func (p Principal) IsAdmin() bool {
	return !p.IsAnonymous && p.UserID > 0 && p.Role == "admin" && len(p.Scopes) == 0
}

func (p Principal) HasScope(scope string) bool {
	if len(p.Scopes) == 0 {
		return true // session/basic auth has full user scopes
	}
	for _, s := range p.Scopes {
		if s == scope || s == "*" {
			return true
		}
	}
	return false
}

// MountInfo is the safe public view of a mount (credentials stripped).
type MountInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Driver   string   `json:"driver"`
	ReadOnly bool     `json:"read_only"`
	Direct   bool     `json:"direct"`
	Source   string   `json:"source"` // "db" | "env" | "cli" | "internal"
	Sort     int      `json:"sort"`
	Caps     vfs.Caps `json:"caps"`
	Perm     Perm     `json:"perm,omitempty"`
}

type mountEntry struct {
	info   MountInfo
	fs     vfs.FS
	local  *vfs.LocalFS
	config map[string]string
}

// ShareAccess carries resolved share metadata alongside a Handle.
type ShareAccess struct {
	ShareID       string
	Kind          string
	MountID       string
	RootPath      string
	Title         string
	TextContent   string
	HasPassword   bool
	Minimal       bool
	MaxFileSize   *int64
	MaxTotalSize  *int64
	TotalUploaded int64
	OwnerID       *int64
}

// Handle is the ONLY way callers can perform file operations.
// Unexported fields ensure handlers cannot bypass Guard.
type Handle struct {
	fs              vfs.FS
	mount           *mountEntry
	root            string // relative root confinement within mount
	perm            Perm
	ro              bool
	aclCheck        func(rel string, need Perm) bool
	deniedDescCheck func(rel string, need Perm) bool
	createdMu       sync.Mutex
	created         map[string]struct{}
}

func (h *Handle) checkACL(resolvedPath string, need Perm) bool {
	if h.aclCheck == nil {
		return true
	}
	return h.aclCheck(resolvedPath, need)
}

func (h *Handle) hasDeniedDescendant(resolvedPath string, need Perm) bool {
	if h.deniedDescCheck == nil {
		return false
	}
	return h.deniedDescCheck(resolvedPath, need)
}

func (h *Handle) recordCreated(resolvedPath string) {
	h.createdMu.Lock()
	defer h.createdMu.Unlock()
	if h.created == nil {
		h.created = make(map[string]struct{}, 2)
	}
	h.created[resolvedPath] = struct{}{}
}

// RollbackCreate removes a single file that was created through this Handle instance.
// It refuses to remove any path not created by this Handle, preserving write-only confinement.
func (h *Handle) RollbackCreate(ctx context.Context, rel string) error {
	if h.ro {
		return ErrReadOnly
	}
	p, err := h.resolve(rel)
	if err != nil {
		return err
	}
	if p == h.root && h.root != "" {
		return ErrForbidden
	}
	h.createdMu.Lock()
	_, ok := h.created[p]
	if ok {
		delete(h.created, p)
	}
	h.createdMu.Unlock()
	if !ok {
		return ErrForbidden
	}
	return h.fs.Remove(ctx, p, false)
}

func (h *Handle) MountID() string { return h.mount.info.ID }
func (h *Handle) ReadOnly() bool  { return h.ro }
func (h *Handle) Perm() Perm      { return h.perm }
func (h *Handle) Caps() vfs.Caps  { return h.fs.Caps() }
func (h *Handle) Direct() bool    { return h.mount.info.Direct }
func (h *Handle) LocalRoot() string {
	if h.mount.local != nil {
		return h.mount.local.RootDir()
	}
	return ""
}

func (h *Handle) resolve(rel string) (string, error) {
	cleaned, err := vfs.CleanRel(rel)
	if err != nil {
		return "", err
	}
	if h.root == "" {
		return cleaned, nil
	}
	if cleaned == "" {
		return h.root, nil
	}
	joined := h.root + "/" + cleaned
	// Verify joined stays confined under h.root
	if joined != h.root && !strings.HasPrefix(joined, h.root+"/") {
		return "", ErrForbidden
	}
	return joined, nil
}

func (h *Handle) stripRoot(full string) string {
	if h.root == "" {
		return full
	}
	if full == h.root {
		return ""
	}
	return strings.TrimPrefix(full, h.root+"/")
}

func (h *Handle) List(ctx context.Context, rel, cursor string, limit int) ([]vfs.Entry, string, error) {
	if !h.perm.Has(PermRead) {
		return nil, "", ErrForbidden
	}
	p, err := h.resolve(rel)
	if err != nil {
		return nil, "", err
	}
	if !h.checkACL(p, PermRead) {
		return nil, "", ErrForbidden
	}
	entries, next, err := h.fs.List(ctx, p, cursor, limit)
	if err != nil {
		return nil, "", err
	}
	if h.aclCheck != nil {
		filtered := entries[:0]
		for _, e := range entries {
			if h.aclCheck(e.Path, PermRead) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}
	if h.root != "" {
		for i := range entries {
			entries[i].Path = h.stripRoot(entries[i].Path)
		}
	}
	return entries, next, nil
}

func (h *Handle) Stat(ctx context.Context, rel string) (vfs.Entry, error) {
	if !h.perm.Has(PermRead) {
		return vfs.Entry{}, ErrForbidden
	}
	p, err := h.resolve(rel)
	if err != nil {
		return vfs.Entry{}, err
	}
	if !h.checkACL(p, PermRead) {
		return vfs.Entry{}, ErrForbidden
	}
	e, err := h.fs.Stat(ctx, p)
	if err != nil {
		return vfs.Entry{}, err
	}
	e.Path = h.stripRoot(e.Path)
	return e, nil
}

func (h *Handle) Open(ctx context.Context, rel string) (vfs.ReadSeekCloser, error) {
	if !h.perm.Has(PermRead) {
		return nil, ErrForbidden
	}
	p, err := h.resolve(rel)
	if err != nil {
		return nil, err
	}
	if !h.checkACL(p, PermRead) {
		return nil, ErrForbidden
	}
	return h.fs.Open(ctx, p)
}

func (h *Handle) Create(ctx context.Context, rel string, size int64) (io.WriteCloser, error) {
	if h.ro {
		return nil, ErrReadOnly
	}
	if !h.perm.Has(PermWrite) {
		return nil, ErrForbidden
	}
	p, err := h.resolve(rel)
	if err != nil {
		return nil, err
	}
	if !h.checkACL(p, PermWrite) {
		return nil, ErrForbidden
	}
	wc, err := h.fs.Create(ctx, p, size)
	if err != nil {
		return nil, err
	}
	h.recordCreated(p)
	return wc, nil
}

func (h *Handle) Mkdir(ctx context.Context, rel string) error {
	if h.ro {
		return ErrReadOnly
	}
	if !h.perm.Has(PermWrite) {
		return ErrForbidden
	}
	p, err := h.resolve(rel)
	if err != nil {
		return err
	}
	if !h.checkACL(p, PermWrite) {
		return ErrForbidden
	}
	return h.fs.Mkdir(ctx, p)
}

func (h *Handle) Remove(ctx context.Context, rel string, recursive bool) error {
	if h.ro {
		return ErrReadOnly
	}
	if !h.perm.Has(PermDelete) {
		return ErrForbidden
	}
	p, err := h.resolve(rel)
	if err != nil {
		return err
	}
	if p == h.root && h.root != "" {
		return ErrForbidden
	}
	if !h.checkACL(p, PermDelete) {
		return ErrForbidden
	}
	if recursive && h.hasDeniedDescendant(p, PermDelete) {
		return ErrForbidden
	}
	return h.fs.Remove(ctx, p, recursive)
}

func (h *Handle) Rename(ctx context.Context, fromRel, toRel string) error {
	if h.ro {
		return ErrReadOnly
	}
	if !h.perm.Has(PermWrite) || !h.perm.Has(PermDelete) {
		return ErrForbidden
	}
	src, err := h.resolve(fromRel)
	if err != nil {
		return err
	}
	dst, err := h.resolve(toRel)
	if err != nil {
		return err
	}
	if !h.checkACL(src, PermWrite|PermDelete) || !h.checkACL(dst, PermWrite) {
		return ErrForbidden
	}
	if h.hasDeniedDescendant(src, PermWrite|PermDelete) {
		return ErrForbidden
	}
	return h.fs.Rename(ctx, src, dst)
}

func (h *Handle) Copy(ctx context.Context, fromRel, toRel string) error {
	if h.ro {
		return ErrReadOnly
	}
	if !h.perm.Has(PermRead) || !h.perm.Has(PermWrite) {
		return ErrForbidden
	}
	src, err := h.resolve(fromRel)
	if err != nil {
		return err
	}
	dst, err := h.resolve(toRel)
	if err != nil {
		return err
	}
	if !h.checkACL(src, PermRead) || !h.checkACL(dst, PermWrite) {
		return ErrForbidden
	}
	if h.aclCheck != nil && (h.hasDeniedDescendant(src, PermRead) || h.hasDeniedDescendant(dst, PermWrite)) {
		if src == "" || dst == "" || dst == src || strings.HasPrefix(dst, src+"/") {
			return vfs.ErrInvalidPath
		}
		return copyFiltered(ctx, h, h, fromRel, toRel, 0)
	}
	return h.fs.Copy(ctx, src, dst)
}

func (h *Handle) PresignGet(ctx context.Context, rel string, ttl time.Duration, filename string) (string, error) {
	if !h.perm.Has(PermRead) {
		return "", ErrForbidden
	}
	ps, ok := h.fs.(vfs.Presigner)
	if !ok {
		return "", vfs.ErrUnsupported
	}
	p, err := h.resolve(rel)
	if err != nil {
		return "", err
	}
	if !h.checkACL(p, PermRead) {
		return "", ErrForbidden
	}
	return ps.PresignGet(ctx, p, ttl, filename)
}

func (h *Handle) PresignMultipart(ctx context.Context, rel string, size int64) (*vfs.MultipartPlan, error) {
	if h.ro {
		return nil, ErrReadOnly
	}
	if !h.perm.Has(PermWrite) {
		return nil, ErrForbidden
	}
	ps, ok := h.fs.(vfs.Presigner)
	if !ok {
		return nil, vfs.ErrUnsupported
	}
	p, err := h.resolve(rel)
	if err != nil {
		return nil, err
	}
	if !h.checkACL(p, PermWrite) {
		return nil, ErrForbidden
	}
	return ps.PresignMultipart(ctx, p, size)
}

func (h *Handle) CompleteMultipart(ctx context.Context, rel, uploadID string, parts []vfs.CompletedPart) error {
	if h.ro {
		return ErrReadOnly
	}
	if !h.perm.Has(PermWrite) {
		return ErrForbidden
	}
	ps, ok := h.fs.(vfs.Presigner)
	if !ok {
		return vfs.ErrUnsupported
	}
	p, err := h.resolve(rel)
	if err != nil {
		return err
	}
	if !h.checkACL(p, PermWrite) {
		return ErrForbidden
	}
	return ps.CompleteMultipart(ctx, p, uploadID, parts)
}

func (h *Handle) AbortMultipart(ctx context.Context, rel, uploadID string) error {
	if h.ro {
		return ErrReadOnly
	}
	if !h.perm.Has(PermWrite) {
		return ErrForbidden
	}
	ps, ok := h.fs.(vfs.Presigner)
	if !ok {
		return vfs.ErrUnsupported
	}
	p, err := h.resolve(rel)
	if err != nil {
		return err
	}
	if !h.checkACL(p, PermWrite) {
		return ErrForbidden
	}
	return ps.AbortMultipart(ctx, p, uploadID)
}

func (h *Handle) CheckCORS(ctx context.Context) (bool, string) {
	cc, ok := h.fs.(vfs.CORSChecker)
	if !ok {
		return false, "当前存储驱动不支持 S3 CORS 检查"
	}
	return cc.CheckCORS(ctx)
}

// Guard is the single gatekeeper that owns all VFS mounts and enforces ACL + share security.
type Guard struct {
	db      *store.DB
	authSvc *auth.Service
	cfg     *config.Config

	reloadMu sync.Mutex
	mu       sync.RWMutex
	mounts   map[string]*mountEntry
	managed  *mountEntry
}

func NewGuard(ctx context.Context, cfg *config.Config, db *store.DB, authSvc *auth.Service) (*Guard, error) {
	g := &Guard{
		db:      db,
		authSvc: authSvc,
		cfg:     cfg,
		mounts:  make(map[string]*mountEntry),
	}

	// Internal managed store directory (data/store)
	storeFS, err := vfs.NewLocal(cfg.StoreDir())
	if err != nil {
		return nil, fmt.Errorf("init managed store: %w", err)
	}
	g.managed = &mountEntry{
		info: MountInfo{
			ID:     ManagedMountID,
			Name:   "Cubby Store",
			Driver: "local",
			Source: "internal",
			Sort:   9999,
			Caps:   storeFS.Caps(),
		},
		fs:    storeFS,
		local: storeFS,
	}

	// Load env mounts & CLI quick mounts
	sortIdx := 0
	for _, spec := range cfg.QuickMounts {
		if err := g.registerSpec(spec, sortIdx); err != nil {
			return nil, fmt.Errorf("quick mount %s: %w", spec.ID, err)
		}
		sortIdx++
	}
	for _, spec := range cfg.EnvMounts {
		if err := g.registerSpec(spec, sortIdx); err != nil {
			return nil, fmt.Errorf("env mount %s: %w", spec.ID, err)
		}
		sortIdx++
	}

	// Bootstrap dufs-style CLI auth rules if provided
	if err := g.bootstrapCLIRules(ctx, cfg.AuthRules); err != nil {
		return nil, err
	}

	// Load DB mounts
	if err := g.ReloadMounts(ctx); err != nil {
		return nil, err
	}

	// If no user-facing mounts exist yet, register a default local mount inside data/files
	// (preserving legacy data/store/files if it already exists on an upgraded installation).
	g.mu.Lock()
	if len(g.mounts) == 0 {
		defaultDir := filepath.Join(cfg.DataDir, "files")
		legacyDir := filepath.Join(cfg.StoreDir(), "files")
		if _, err := os.Stat(legacyDir); err == nil {
			defaultDir = legacyDir
		}
		lfs, err := vfs.NewLocal(defaultDir)
		if err == nil {
			g.mounts["home"] = &mountEntry{
				info: MountInfo{
					ID:       "home",
					Name:     "我的空间",
					Driver:   "local",
					ReadOnly: cfg.ReadOnly,
					Source:   "db",
					Sort:     0,
					Caps:     lfs.Caps(),
				},
				fs:    lfs,
				local: lfs,
				config: map[string]string{
					"path": defaultDir,
				},
			}
			_ = db.SaveMount(ctx, store.MountRecord{
				ID:       "home",
				Name:     "我的空间",
				Driver:   "local",
				Config:   map[string]string{"path": defaultDir},
				ReadOnly: cfg.ReadOnly,
				Source:   "db",
				Sort:     0,
			})
		}
	}
	g.mu.Unlock()

	return g, nil
}

func (g *Guard) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var errs []error
	for _, m := range g.mounts {
		if m.fs != nil {
			errs = append(errs, m.fs.Close())
		}
	}
	if g.managed != nil && g.managed.fs != nil {
		errs = append(errs, g.managed.fs.Close())
	}
	return errors.Join(errs...)
}

func buildFS(driver string, direct bool, cfg map[string]string) (vfs.FS, *vfs.LocalFS, error) {
	switch driver {
	case "local":
		p := cfg["path"]
		if p == "" {
			return nil, nil, errors.New("local mount requires 'path'")
		}
		lfs, err := vfs.NewLocal(p)
		return lfs, lfs, err
	case "s3":
		useSSL := true
		if v := strings.ToLower(cfg["use_ssl"]); v == "false" || v == "0" {
			useSSL = false
		}
		forcePath := strings.ToLower(cfg["force_path_style"]) == "true" || cfg["force_path_style"] == "1"
		s3fs, err := vfs.NewS3(vfs.S3Config{
			Endpoint:       cfg["endpoint"],
			Region:         cfg["region"],
			Bucket:         cfg["bucket"],
			AccessKey:      cfg["access_key"],
			SecretKey:      cfg["secret_key"],
			Prefix:         cfg["prefix"],
			UseSSL:         useSSL,
			ForcePathStyle: forcePath,
			Direct:         direct,
		})
		return s3fs, nil, err
	case "webdav":
		wfs, err := vfs.NewWebDAV(vfs.WebDAVConfig{
			URL:    cfg["url"],
			User:   cfg["user"],
			Pass:   cfg["pass"],
			Prefix: cfg["prefix"],
		})
		return wfs, nil, err
	default:
		return nil, nil, fmt.Errorf("unsupported storage driver %q", driver)
	}
}

func (g *Guard) registerSpec(spec config.MountSpec, sortOrder int) error {
	fsImpl, lfs, err := buildFS(spec.Driver, spec.Direct, spec.Config)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mounts[spec.ID] = &mountEntry{
		info: MountInfo{
			ID:       spec.ID,
			Name:     spec.Name,
			Driver:   spec.Driver,
			ReadOnly: spec.ReadOnly || g.cfg.ReadOnly,
			Direct:   spec.Direct,
			Source:   spec.Source,
			Sort:     sortOrder,
			Caps:     fsImpl.Caps(),
		},
		fs:     fsImpl,
		local:  lfs,
		config: spec.Config,
	}
	return nil
}

func (g *Guard) bootstrapCLIRules(ctx context.Context, rawRules []string) error {
	if len(rawRules) == 0 {
		return nil
	}
	var cliMounts []string
	g.mu.RLock()
	for id, m := range g.mounts {
		if m.info.Source == "cli" {
			cliMounts = append(cliMounts, id)
		}
	}
	g.mu.RUnlock()
	sort.Strings(cliMounts)
	if len(cliMounts) == 0 {
		cliMounts = []string{"home"}
	}

	existingACL, _ := g.db.ListACL(ctx)
	hasRule := func(uid *int64, mountID, pfx string) bool {
		for _, r := range existingACL {
			sameUser := (uid == nil && r.UserID == nil) || (uid != nil && r.UserID != nil && *uid == *r.UserID)
			if sameUser && r.MountID == mountID && r.PathPrefix == pfx {
				return true
			}
		}
		return false
	}

	for i, raw := range rawRules {
		parsed, err := ParseDufsAuthRule(raw)
		if err != nil {
			return err
		}
		var uidPtr *int64
		if !parsed.Anonymous {
			u, err := g.db.GetUserByUsername(ctx, parsed.Username)
			if err != nil {
				return err
			}
			if u == nil {
				hash := parsed.Password
				if !auth.IsHashedPassword(hash) {
					hash, err = auth.HashPassword(parsed.Password)
					if err != nil {
						return err
					}
				}
				role := "user"
				if i == 0 || strings.EqualFold(parsed.Username, "admin") {
					role = "admin"
				}
				u, err = g.db.CreateUser(ctx, parsed.Username, hash, role, "")
				if err != nil {
					return err
				}
				if g.authSvc != nil {
					g.authSvc.ClearSetupToken()
				}
			}
			uid := u.ID
			uidPtr = &uid
		}
		for _, r := range parsed.Rules {
			targetMounts := []string{r.MountID}
			if r.MountID == "" {
				targetMounts = cliMounts
			}
			for _, mid := range targetMounts {
				if !hasRule(uidPtr, mid, r.PathPrefix) {
					if _, err := g.db.CreateACL(ctx, uidPtr, mid, r.PathPrefix, uint8(r.Perm)); err != nil {
						return err
					}
					existingACL = append(existingACL, store.ACLRule{
						UserID:     uidPtr,
						MountID:    mid,
						PathPrefix: r.PathPrefix,
						Perm:       uint8(r.Perm),
					})
				}
			}
		}
	}
	return nil
}

// ReloadMounts synchronizes DB mounts into Guard's live registry while preserving env/cli mounts
// and keeping unchanged DB mount VFS handles (e.g., os.Root) open for active concurrent transfers.
func (g *Guard) ReloadMounts(ctx context.Context) error {
	g.reloadMu.Lock()
	defer g.reloadMu.Unlock()

	records, err := g.db.ListMounts(ctx)
	if err != nil {
		return err
	}

	// Snapshot existing DB and non-DB mounts without holding lock across buildFS.
	g.mu.RLock()
	existingDB := make(map[string]*mountEntry)
	nonDB := make(map[string]bool)
	for id, entry := range g.mounts {
		if entry.info.Source == "db" {
			existingDB[id] = entry
		} else {
			nonDB[id] = true
		}
	}
	g.mu.RUnlock()

	nextDB := make(map[string]*mountEntry, len(records))
	reusedFS := make(map[vfs.FS]bool)
	for _, rec := range records {
		if nonDB[rec.ID] {
			continue // env & cli take priority
		}
		wantRO := rec.ReadOnly || g.cfg.ReadOnly
		if old, ok := existingDB[rec.ID]; ok &&
			old.info.Driver == rec.Driver &&
			old.info.Direct == rec.Direct &&
			maps.Equal(old.config, rec.Config) {
			// Underlying VFS config is unchanged: reuse existing FS handle without closing it!
			reusedFS[old.fs] = true
			if old.info.Name == rec.Name && old.info.ReadOnly == wantRO && old.info.Sort == rec.Sort {
				nextDB[rec.ID] = old
			} else {
				nextDB[rec.ID] = &mountEntry{
					info: MountInfo{
						ID:       rec.ID,
						Name:     rec.Name,
						Driver:   rec.Driver,
						ReadOnly: wantRO,
						Direct:   rec.Direct,
						Source:   "db",
						Sort:     rec.Sort,
						Caps:     old.fs.Caps(),
					},
					fs:     old.fs,
					local:  old.local,
					config: maps.Clone(rec.Config),
				}
			}
			continue
		}

		fsImpl, lfs, err := buildFS(rec.Driver, rec.Direct, rec.Config)
		if err != nil {
			continue // skip misconfigured mount rather than crashing startup
		}
		nextDB[rec.ID] = &mountEntry{
			info: MountInfo{
				ID:       rec.ID,
				Name:     rec.Name,
				Driver:   rec.Driver,
				ReadOnly: wantRO,
				Direct:   rec.Direct,
				Source:   "db",
				Sort:     rec.Sort,
				Caps:     fsImpl.Caps(),
			},
			fs:     fsImpl,
			local:  lfs,
			config: maps.Clone(rec.Config),
		}
	}

	var toClose []vfs.FS
	g.mu.Lock()
	for id, entry := range g.mounts {
		if entry.info.Source != "db" {
			continue
		}
		if !reusedFS[entry.fs] && entry.fs != nil {
			toClose = append(toClose, entry.fs)
		}
		delete(g.mounts, id)
	}
	for id, entry := range nextDB {
		if existing, exists := g.mounts[id]; exists && existing.info.Source != "db" {
			if !reusedFS[entry.fs] && entry.fs != nil {
				toClose = append(toClose, entry.fs)
			}
			continue
		}
		g.mounts[id] = entry
	}
	g.mu.Unlock()

	for _, fsImpl := range toClose {
		_ = fsImpl.Close()
	}
	return nil
}

// TestMountConfig tests whether a mount configuration can be constructed and accessed.
func TestMountConfig(ctx context.Context, driver string, direct bool, cfg map[string]string) error {
	fsImpl, _, err := buildFS(driver, direct, cfg)
	if err != nil {
		return err
	}
	defer fsImpl.Close()
	_, _, err = fsImpl.List(ctx, "", "", 1)
	return err
}

func (g *Guard) getMount(mountID string) *mountEntry {
	if mountID == ManagedMountID {
		return g.managed
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.mounts[mountID]
}

// ListMountsForUser returns all mounts accessible by principal p.
func (g *Guard) ListMountsForUser(ctx context.Context, p Principal) ([]MountInfo, error) {
	if !p.HasScope("files:read") && !p.HasScope("mcp") {
		return []MountInfo{}, nil
	}
	acls, err := g.db.ListACL(ctx)
	if err != nil {
		return nil, err
	}

	g.mu.RLock()
	entries := make([]*mountEntry, 0, len(g.mounts))
	for _, m := range g.mounts {
		entries = append(entries, m)
	}
	g.mu.RUnlock()

	var out []MountInfo
	for _, m := range entries {
		perm := g.resolveUserPerm(p, m.info.ID, "", acls)
		if perm == 0 {
			// Also check if user has access to ANY subpath inside this mount
			if hasAnySubpathAccess(p, m.info.ID, acls) {
				perm = PermRead
			}
		}
		if perm == 0 {
			continue
		}
		info := m.info
		if info.ReadOnly {
			perm &^= (PermWrite | PermDelete)
		}
		info.Perm = perm
		out = append(out, info)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Sort != out[j].Sort {
			return out[i].Sort < out[j].Sort
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// ListAllMountsAdmin returns all mounts (including env/cli/db) for the admin management UI, with secrets masked.
func (g *Guard) ListAllMountsAdmin() []map[string]any {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]map[string]any, 0, len(g.mounts))
	for _, m := range g.mounts {
		safeCfg := map[string]string{}
		for k, v := range m.config {
			if strings.Contains(k, "secret") || strings.Contains(k, "pass") {
				if v != "" {
					safeCfg[k] = "••••••••"
				}
			} else {
				safeCfg[k] = v
			}
		}
		out = append(out, map[string]any{
			"id":        m.info.ID,
			"name":      m.info.Name,
			"driver":    m.info.Driver,
			"read_only": m.info.ReadOnly,
			"direct":    m.info.Direct,
			"source":    m.info.Source,
			"sort":      m.info.Sort,
			"caps":      m.info.Caps,
			"config":    safeCfg,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["sort"].(int) < out[j]["sort"].(int)
	})
	return out
}

func hasAnySubpathAccess(p Principal, mountID string, acls []store.ACLRule) bool {
	if p.IsAdmin() {
		return true
	}
	for _, r := range acls {
		if r.MountID != mountID && r.MountID != "*" {
			continue
		}
		if r.UserID == nil && r.Perm != 0 {
			return true
		}
		if !p.IsAnonymous && r.UserID != nil && *r.UserID == p.UserID && r.Perm != 0 {
			return true
		}
	}
	return false
}

func (g *Guard) resolveUserPerm(p Principal, mountID, relPath string, acls []store.ACLRule) Perm {
	// Token scope enforcement
	if len(p.Scopes) > 0 {
		var scopeMask Perm
		if p.HasScope("files:read") || p.HasScope("mcp") {
			scopeMask |= PermRead
		}
		if p.HasScope("files:write") {
			scopeMask |= PermWrite | PermDelete
		}
		if p.HasScope("shares") || p.HasScope("mcp") {
			scopeMask |= PermShare
		}
		if scopeMask == 0 {
			return 0
		}
		base := g.resolveRawACL(p, mountID, relPath, acls)
		return base & scopeMask
	}
	return g.resolveRawACL(p, mountID, relPath, acls)
}

func (g *Guard) resolveRawACL(p Principal, mountID, relPath string, acls []store.ACLRule) Perm {
	if !p.IsAnonymous && p.UserID > 0 && p.Role == "admin" {
		return PermAll
	}
	bestLen := -1
	var bestPerm Perm
	bestIsUser := false

	for _, r := range acls {
		if r.MountID != mountID && r.MountID != "*" {
			continue
		}
		isUserMatch := !p.IsAnonymous && r.UserID != nil && *r.UserID == p.UserID
		isAnonMatch := r.UserID == nil
		if !isUserMatch && !isAnonMatch {
			continue
		}
		matched, mlen := matchPrefix(r.PathPrefix, relPath)
		if !matched {
			continue
		}
		// Prefer longer prefix; on tie prefer user-specific rule over anonymous rule.
		if mlen > bestLen || (mlen == bestLen && isUserMatch && !bestIsUser) {
			bestLen = mlen
			bestPerm = Perm(r.Perm)
			bestIsUser = isUserMatch
		}
	}
	// If regular logged-in user and NO ACL rules exist in the table at all, deny by default
	// unless an explicit rule grants access. Admins already returned PermAll above.
	return bestPerm
}

func (g *Guard) hasDeniedDescendant(p Principal, mountID, baseRel string, need Perm, acls []store.ACLRule) bool {
	if p.IsAdmin() {
		return false
	}
	for _, r := range acls {
		if r.MountID != mountID && r.MountID != "*" {
			continue
		}
		ruleRel := strings.Trim(normalizePrefix(r.PathPrefix), "/")
		if ruleRel == "" {
			continue
		}
		if baseRel != "" && !strings.HasPrefix(ruleRel, baseRel+"/") {
			continue
		}
		if !g.resolveUserPerm(p, mountID, ruleRel, acls).Has(need) {
			return true
		}
	}
	return false
}

func (g *Guard) makeACLChecks(p Principal, m *mountEntry, acls []store.ACLRule) (func(rel string, need Perm) bool, func(rel string, need Perm) bool) {
	mountID := m.info.ID
	ro := m.info.ReadOnly
	aclCheck := func(rel string, need Perm) bool {
		ep := g.resolveUserPerm(p, mountID, rel, acls)
		if ro {
			ep &^= (PermWrite | PermDelete)
		}
		return ep.Has(need)
	}
	deniedDesc := func(rel string, need Perm) bool {
		return g.hasDeniedDescendant(p, mountID, rel, need, acls)
	}
	return aclCheck, deniedDesc
}

// ForUser authorizes a user/anonymous principal for mountID + relPath with required permission need.
func (g *Guard) ForUser(ctx context.Context, p Principal, mountID, relPath string, need Perm) (*Handle, string, error) {
	if mountID == ManagedMountID {
		return nil, "", ErrForbidden
	}
	cleaned, err := vfs.CleanRel(relPath)
	if err != nil {
		return nil, "", err
	}
	m := g.getMount(mountID)
	if m == nil {
		return nil, "", ErrMountNotFound
	}
	acls, err := g.db.ListACL(ctx)
	if err != nil {
		return nil, "", err
	}
	perm := g.resolveUserPerm(p, mountID, cleaned, acls)
	if perm == 0 {
		if p.IsAnonymous {
			return nil, "", ErrUnauthenticated
		}
		return nil, "", ErrForbidden
	}
	if m.info.ReadOnly {
		perm &^= (PermWrite | PermDelete)
		if need&(PermWrite|PermDelete) != 0 {
			return nil, "", ErrReadOnly
		}
	}
	if !perm.Has(need) {
		if p.IsAnonymous {
			return nil, "", ErrUnauthenticated
		}
		return nil, "", ErrForbidden
	}
	aclCheck, deniedDesc := g.makeACLChecks(p, m, acls)
	return &Handle{
		fs:              m.fs,
		mount:           m,
		root:            "",
		perm:            perm,
		ro:              m.info.ReadOnly,
		aclCheck:        aclCheck,
		deniedDescCheck: deniedDesc,
	}, cleaned, nil
}

// Copy authorizes copying fromRel (requiring PermRead + subtree read ACL) to toRel
// (requiring PermWrite + subtree write ACL) within mountID, allowing copies from
// a read-only directory into a writable directory.
func (g *Guard) Copy(ctx context.Context, p Principal, mountID, fromRel, toRel string) error {
	if mountID == ManagedMountID {
		return ErrForbidden
	}
	src, err := vfs.CleanRel(fromRel)
	if err != nil {
		return err
	}
	dst, err := vfs.CleanRel(toRel)
	if err != nil {
		return err
	}
	if src == "" || dst == "" {
		return vfs.ErrInvalidPath
	}
	if dst == src || strings.HasPrefix(dst, src+"/") {
		return fmt.Errorf("%w: cannot copy path into itself", vfs.ErrInvalidPath)
	}
	m := g.getMount(mountID)
	if m == nil {
		return ErrMountNotFound
	}
	if m.info.ReadOnly {
		return ErrReadOnly
	}
	acls, err := g.db.ListACL(ctx)
	if err != nil {
		return err
	}
	srcPerm := g.resolveUserPerm(p, mountID, src, acls)
	if !srcPerm.Has(PermRead) {
		if p.IsAnonymous {
			return ErrUnauthenticated
		}
		return ErrForbidden
	}
	dstPerm := g.resolveUserPerm(p, mountID, dst, acls)
	if !dstPerm.Has(PermWrite) {
		if p.IsAnonymous {
			return ErrUnauthenticated
		}
		return ErrForbidden
	}
	if !g.hasDeniedDescendant(p, mountID, src, PermRead, acls) && !g.hasDeniedDescendant(p, mountID, dst, PermWrite, acls) {
		return m.fs.Copy(ctx, src, dst)
	}
	aclCheck, deniedDesc := g.makeACLChecks(p, m, acls)
	srcH := &Handle{
		fs:              m.fs,
		mount:           m,
		root:            "",
		perm:            PermRead,
		ro:              true,
		aclCheck:        aclCheck,
		deniedDescCheck: deniedDesc,
	}
	dstH := &Handle{
		fs:              m.fs,
		mount:           m,
		root:            "",
		perm:            PermWrite,
		ro:              false,
		aclCheck:        aclCheck,
		deniedDescCheck: deniedDesc,
	}
	return copyFiltered(ctx, srcH, dstH, src, dst, 0)
}

func copyFiltered(ctx context.Context, srcH, dstH *Handle, curSrc, curDst string, depth int) error {
	if depth > 64 {
		return fmt.Errorf("%w: copy recursion depth exceeded", vfs.ErrInvalidPath)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	st, err := srcH.Stat(ctx, curSrc)
	if err != nil {
		return err
	}
	if !st.IsDir {
		rc, err := srcH.Open(ctx, curSrc)
		if err != nil {
			return err
		}
		defer rc.Close()
		wc, err := dstH.Create(ctx, curDst, st.Size)
		if err != nil {
			return err
		}
		if _, err := vfs.CopyBuffered(wc, rc); err != nil {
			_ = wc.Close()
			return err
		}
		return wc.Close()
	}
	if err := dstH.Mkdir(ctx, curDst); err != nil {
		return err
	}
	cursor := ""
	for {
		entries, next, err := srcH.List(ctx, curSrc, cursor, 500)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.IsDir && e.IsSymlink {
				continue
			}
			childDst := e.Name
			if curDst != "" {
				childDst = curDst + "/" + e.Name
			}
			if err := copyFiltered(ctx, srcH, dstH, e.Path, childDst, depth+1); err != nil {
				return err
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return nil
}

// ForManaged returns a confined Handle inside data/store/<subroot> for internal services
// (managed share files, memo attachments, inbox drops, localsend receives).
func (g *Guard) ForManaged(ctx context.Context, subroot string, need Perm) (*Handle, error) {
	cleaned, err := vfs.CleanRel(subroot)
	if err != nil {
		return nil, err
	}
	if cleaned != "" && need.Has(PermWrite) {
		_ = g.managed.fs.Mkdir(ctx, cleaned)
	}
	return &Handle{
		fs:    g.managed.fs,
		mount: g.managed,
		root:  cleaned,
		perm:  need,
		ro:    false,
	}, nil
}

var crockfordCodeReplacer = strings.NewReplacer(
	"-", "",
	" ", "",
	"\t", "",
	"\r", "",
	"\n", "",
	"I", "1",
	"L", "1",
	"O", "0",
)

func normalizeCrockfordCode(in string) string {
	return crockfordCodeReplacer.Replace(strings.ToUpper(strings.TrimSpace(in)))
}

// ForShare is the single authorization choke-point for all public share/dropzone file access.
// Checks: exists -> not revoked -> not expired -> downloads remaining -> password unlocked ->
// kind allows operation (dropzone is write-only, code/link are read-only) -> subpath confinement.
func (g *Guard) ForShare(ctx context.Context, shareToken, unlockCookie, subpath string, need Perm) (*Handle, *ShareAccess, error) {
	if shareToken == "" {
		return nil, nil, ErrShareNotFound
	}
	normCode := normalizeCrockfordCode(shareToken)
	var codeArg any
	if normCode != "" {
		codeArg = normCode
	}
	row := g.db.Read.QueryRowContext(ctx, `
		SELECT id, kind, owner_id, title, text_content, mount_id, path, password_hash,
		       expires_at, max_downloads, downloads, max_file_size, max_total_size,
		       total_uploaded, minimal, revoked
		FROM shares
		WHERE id = ? OR slug = ? OR code = ?
		LIMIT 1
	`, shareToken, shareToken, codeArg)

	var (
		sa           ShareAccess
		ownerID      sql.NullInt64
		passwordHash string
		expiresAt    sql.NullInt64
		maxDownloads sql.NullInt64
		downloads    int64
		maxFileSize  sql.NullInt64
		maxTotalSize sql.NullInt64
		minimal      int
		revoked      int
	)
	if err := row.Scan(
		&sa.ShareID, &sa.Kind, &ownerID, &sa.Title, &sa.TextContent,
		&sa.MountID, &sa.RootPath, &passwordHash,
		&expiresAt, &maxDownloads, &downloads,
		&maxFileSize, &maxTotalSize, &sa.TotalUploaded,
		&minimal, &revoked,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrShareNotFound
		}
		return nil, nil, err
	}
	if ownerID.Valid {
		v := ownerID.Int64
		sa.OwnerID = &v
	}
	if maxFileSize.Valid {
		v := maxFileSize.Int64
		sa.MaxFileSize = &v
	}
	if maxTotalSize.Valid {
		v := maxTotalSize.Int64
		sa.MaxTotalSize = &v
	}
	sa.HasPassword = passwordHash != ""
	sa.Minimal = minimal != 0

	// 1. Not revoked
	if revoked != 0 {
		return nil, nil, ErrShareNotFound
	}
	// 2. Not expired
	now := time.Now().Unix()
	if expiresAt.Valid && expiresAt.Int64 > 0 && expiresAt.Int64 <= now {
		return nil, nil, ErrShareExpired
	}
	// 3. Downloads not exhausted (for read operations)
	if need.Has(PermRead) && maxDownloads.Valid && maxDownloads.Int64 > 0 && downloads >= maxDownloads.Int64 {
		return nil, nil, ErrShareExpired
	}
	// 4. Password unlocked
	if passwordHash != "" {
		if g.authSvc == nil || !g.authSvc.VerifyShareUnlock(sa.ShareID, unlockCookie) {
			return nil, &sa, ErrShareLocked
		}
	}
	// 5. Kind operation enforcement (CRITICAL: dropzone NEVER allows Read/List!)
	switch sa.Kind {
	case "dropzone":
		if need != PermWrite {
			return nil, nil, ErrForbidden
		}
	case "code", "link":
		if need != PermRead {
			return nil, nil, ErrForbidden
		}
	default:
		return nil, nil, ErrForbidden
	}

	// Validate subpath stays clean (no traversal)
	if _, err := vfs.CleanRel(subpath); err != nil {
		return nil, nil, ErrForbidden
	}

	// If share points to a mount/path directly (e.g. folder link or dropzone landing dir)
	if sa.MountID != "" {
		m := g.getMount(sa.MountID)
		if m == nil {
			return nil, nil, ErrMountNotFound
		}
		rootClean, err := vfs.CleanRel(sa.RootPath)
		if err != nil {
			return nil, nil, ErrForbidden
		}
		if sa.Kind == "dropzone" {
			if m.info.ReadOnly {
				return nil, nil, ErrReadOnly
			}
			if rootClean != "" {
				_ = m.fs.Mkdir(ctx, rootClean)
			}
			return &Handle{
				fs:    m.fs,
				mount: m,
				root:  rootClean,
				perm:  PermWrite,
				ro:    false,
			}, &sa, nil
		}
		return &Handle{
			fs:    m.fs,
			mount: m,
			root:  rootClean,
			perm:  PermRead,
			ro:    true,
		}, &sa, nil
	}

	// Share uses share_items (managed files or single referenced items) — return nil handle with metadata
	return nil, &sa, nil
}

// ForShareItem returns a single-file read-only Handle for a specific item inside an authorized share.
func (g *Guard) ForShareItem(ctx context.Context, shareToken, unlockCookie string, itemID int64) (*Handle, *ShareAccess, string, string, error) {
	_, sa, err := g.ForShare(ctx, shareToken, unlockCookie, "", PermRead)
	if err != nil {
		return nil, sa, "", "", err
	}
	var mountID, itemPath, name string
	err = g.db.Read.QueryRowContext(ctx,
		"SELECT mount_id, path, name FROM share_items WHERE id = ? AND share_id = ?",
		itemID, sa.ShareID,
	).Scan(&mountID, &itemPath, &name)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, "", "", ErrShareNotFound
		}
		return nil, nil, "", "", err
	}
	m := g.getMount(mountID)
	if m == nil {
		return nil, nil, "", "", ErrMountNotFound
	}
	cleanItem, err := vfs.CleanRel(itemPath)
	if err != nil {
		return nil, nil, "", "", ErrForbidden
	}
	// Confine Handle root to the exact file's parent or exact file path
	h := &Handle{
		fs:    m.fs,
		mount: m,
		root:  cleanItem,
		perm:  PermRead,
		ro:    true,
	}
	return h, sa, cleanItem, name, nil
}

// ForShareSoleItem returns a single-file read-only Handle when an authorized share points to
// exactly one share_items entry (used by public direct links /r/{token}/{filename}).
func (g *Guard) ForShareSoleItem(ctx context.Context, shareToken, unlockCookie string) (*Handle, *ShareAccess, string, string, error) {
	_, sa, err := g.ForShare(ctx, shareToken, unlockCookie, "", PermRead)
	if err != nil {
		return nil, sa, "", "", err
	}
	rows, err := g.db.Read.QueryContext(ctx,
		"SELECT mount_id, path, name FROM share_items WHERE share_id = ? ORDER BY id ASC LIMIT 2",
		sa.ShareID,
	)
	if err != nil {
		return nil, sa, "", "", err
	}
	defer rows.Close()
	type rowItem struct{ mountID, itemPath, name string }
	var found []rowItem
	for rows.Next() {
		var it rowItem
		if err := rows.Scan(&it.mountID, &it.itemPath, &it.name); err != nil {
			return nil, sa, "", "", err
		}
		found = append(found, it)
	}
	if len(found) != 1 {
		return nil, sa, "", "", ErrShareNotFound
	}
	it := found[0]
	m := g.getMount(it.mountID)
	if m == nil {
		return nil, sa, "", "", ErrMountNotFound
	}
	cleanItem, err := vfs.CleanRel(it.itemPath)
	if err != nil {
		return nil, sa, "", "", ErrForbidden
	}
	h := &Handle{
		fs:    m.fs,
		mount: m,
		root:  cleanItem,
		perm:  PermRead,
		ro:    true,
	}
	return h, sa, cleanItem, it.name, nil
}
