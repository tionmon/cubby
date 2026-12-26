package share

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

var (
	ErrNotFound      = errors.New("share: not found")
	ErrExpired       = errors.New("share: expired or download limit reached")
	ErrLocked        = errors.New("share: password required")
	ErrBadPassword   = errors.New("share: invalid password")
	ErrGuestDisabled = errors.New("share: guest upload is disabled")
	ErrQuotaExceeded = errors.New("share: quota exceeded")
	ErrInvalidSlug   = errors.New("share: invalid slug (2-64 chars: letters, digits, dot, dash, underscore)")
	slugRe           = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,63}$`)
)

func isValidSlug(s string) bool {
	return slugRe.MatchString(s) && !strings.Contains(s, "..")
}

type Share struct {
	ID            string      `json:"id"`
	Kind          string      `json:"kind"` // code | link | dropzone
	Code          string      `json:"code,omitempty"`
	CodeFormatted string      `json:"code_formatted,omitempty"`
	Slug          string      `json:"slug,omitempty"`
	OwnerID       *int64      `json:"owner_id,omitempty"`
	Title         string      `json:"title"`
	TextContent   string      `json:"text_content,omitempty"`
	MountID       string      `json:"mount_id,omitempty"`
	Path          string      `json:"path,omitempty"`
	HasPassword   bool        `json:"has_password"`
	ExpiresAt     *int64      `json:"expires_at,omitempty"`
	MaxDownloads  *int64      `json:"max_downloads,omitempty"`
	Downloads     int64       `json:"downloads"`
	MaxFileSize   *int64      `json:"max_file_size,omitempty"`
	MaxTotalSize  *int64      `json:"max_total_size,omitempty"`
	TotalUploaded int64       `json:"total_uploaded"`
	Minimal       bool        `json:"minimal"`
	Revoked       bool        `json:"revoked"`
	CreatedIP     string      `json:"created_ip,omitempty"`
	CreatedAt     int64       `json:"created_at"`
	Items         []ShareItem `json:"items,omitempty"`
	Locked        bool        `json:"locked,omitempty"`
	IsDir         bool        `json:"is_dir,omitempty"`
}

type ShareItem struct {
	ID      int64  `json:"id"`
	ShareID string `json:"share_id"`
	MountID string `json:"mount_id,omitempty"`
	Path    string `json:"path,omitempty"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Mime    string `json:"mime"`
	Managed bool   `json:"managed"`
}

type InboxItem struct {
	ID        int64  `json:"id"`
	Source    string `json:"source"` // dropzone | localsend | guest
	ShareID   string `json:"share_id,omitempty"`
	Sender    string `json:"sender"`
	Note      string `json:"note"`
	MountID   string `json:"mount_id"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Mime      string `json:"mime"`
	OwnerID   *int64 `json:"owner_id,omitempty"`
	Read      bool   `json:"read"`
	CreatedAt int64  `json:"created_at"`
}

type CreateReq struct {
	Kind          string   `json:"kind"` // code | link | dropzone
	Title         string   `json:"title"`
	TextContent   string   `json:"text_content"`
	MountID       string   `json:"mount_id"`
	Path          string   `json:"path"`
	Paths         []string `json:"paths"` // optional multiple files from MountID
	Slug          string   `json:"slug"`
	Password      string   `json:"password"`
	ExpireSeconds int64    `json:"expire_seconds"`
	MaxDownloads  int64    `json:"max_downloads"`
	MaxFileSize   int64    `json:"max_file_size"`
	MaxTotalSize  int64    `json:"max_total_size"`
	Minimal       *bool    `json:"minimal"`
	CodeLength    int      `json:"code_length"`
}

type GuestPolicy struct {
	UploadEnabled bool  `json:"upload_enabled"`
	MaxFileSize   int64 `json:"max_file_size"`
	MaxExpireSec  int64 `json:"max_expire_seconds"`
	Quota         int64 `json:"quota"`
}

type Service struct {
	db      *store.DB
	guard   *access.Guard
	authSvc *auth.Service
	cfg     *config.Config
}

func New(db *store.DB, guard *access.Guard, authSvc *auth.Service, cfg *config.Config) *Service {
	return &Service{db: db, guard: guard, authSvc: authSvc, cfg: cfg}
}

// GuestPolicy returns the effective guest upload policy (DB settings override config defaults).
func (s *Service) GuestPolicy(ctx context.Context) GuestPolicy {
	maxFile, _ := config.ParseByteSize(s.cfg.Guest.MaxFileSize)
	quota, _ := config.ParseByteSize(s.cfg.Guest.Quota)
	maxExpDur, _ := time.ParseDuration(s.cfg.Guest.MaxExpire)
	p := GuestPolicy{
		UploadEnabled: s.cfg.Guest.UploadEnabled,
		MaxFileSize:   maxFile,
		MaxExpireSec:  int64(maxExpDur.Seconds()),
		Quota:         quota,
	}
	settings, err := s.db.GetAllSettings(ctx)
	if err != nil {
		return p
	}
	if v, ok := settings["guest.upload_enabled"]; ok {
		p.UploadEnabled = v == "true" || v == "1"
	}
	if v, ok := settings["guest.max_file_size"]; ok {
		if n, err := config.ParseByteSize(v); err == nil && n > 0 {
			p.MaxFileSize = n
		}
	}
	if v, ok := settings["guest.max_expire_seconds"]; ok {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
			p.MaxExpireSec = n
		}
	}
	if v, ok := settings["guest.quota"]; ok {
		if n, err := config.ParseByteSize(v); err == nil && n > 0 {
			p.Quota = n
		}
	}
	return p
}

func (s *Service) Create(ctx context.Context, p access.Principal, req CreateReq) (*Share, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	if !p.HasScope("shares") && !p.HasScope("mcp") {
		return nil, access.ErrForbidden
	}
	if req.Kind != "code" && req.Kind != "link" && req.Kind != "dropzone" {
		return nil, errors.New("kind must be code, link, or dropzone")
	}

	now := time.Now().Unix()
	var expPtr *int64
	if req.ExpireSeconds > 0 {
		e := now + req.ExpireSeconds
		expPtr = &e
	}
	var maxDlPtr *int64
	if req.MaxDownloads > 0 {
		v := req.MaxDownloads
		maxDlPtr = &v
	}
	var maxFilePtr *int64
	if req.MaxFileSize > 0 {
		v := req.MaxFileSize
		maxFilePtr = &v
	}
	var maxTotalPtr *int64
	if req.MaxTotalSize > 0 {
		v := req.MaxTotalSize
		maxTotalPtr = &v
	}

	var pwHash string
	if req.Password != "" {
		var err error
		pwHash, err = auth.HashPassword(req.Password)
		if err != nil {
			return nil, err
		}
	}

	var slug string
	if req.Slug != "" {
		if !isValidSlug(req.Slug) {
			return nil, ErrInvalidSlug
		}
		slug = req.Slug
	}

	minimal := true
	if req.Minimal != nil {
		minimal = *req.Minimal
	}

	var (
		shareMount string
		sharePath  string
		items      []ShareItem
	)

	switch req.Kind {
	case "dropzone":
		if req.MountID == "" {
			return nil, errors.New("dropzone requires target mount_id")
		}
		h, cleaned, err := s.guard.ForUser(ctx, p, req.MountID, req.Path, access.PermWrite)
		if err != nil {
			return nil, err
		}
		if cleaned != "" {
			_ = h.Mkdir(ctx, cleaned)
		}
		shareMount = req.MountID
		sharePath = cleaned
	case "link", "code":
		// Optional mount file/dir references (including mount root when Path == "" and len(Paths) == 0)
		if req.MountID != "" {
			paths := req.Paths
			if len(paths) == 0 {
				paths = []string{req.Path}
			}
			if len(paths) == 1 {
				h, cleaned, err := s.guard.ForUser(ctx, p, req.MountID, paths[0], access.PermShare|access.PermRead)
				if err != nil {
					return nil, err
				}
				st, err := h.Stat(ctx, cleaned)
				if err != nil {
					return nil, err
				}
				if st.IsDir {
					shareMount = req.MountID
					sharePath = cleaned
				} else {
					items = append(items, ShareItem{
						MountID: req.MountID,
						Path:    cleaned,
						Name:    st.Name,
						Size:    st.Size,
						Mime:    st.Mime,
						Managed: false,
					})
				}
			} else if len(paths) > 1 {
				for _, rp := range paths {
					h, cleaned, err := s.guard.ForUser(ctx, p, req.MountID, rp, access.PermShare|access.PermRead)
					if err != nil {
						return nil, err
					}
					st, err := h.Stat(ctx, cleaned)
					if err != nil || st.IsDir {
						continue
					}
					items = append(items, ShareItem{
						MountID: req.MountID,
						Path:    cleaned,
						Name:    st.Name,
						Size:    st.Size,
						Mime:    st.Mime,
						Managed: false,
					})
				}
			}
		}
	}

	var code string
	if req.Kind == "code" {
		codeLen := s.cfg.Share.CodeLength
		if req.CodeLength >= 6 && req.CodeLength <= 10 {
			codeLen = req.CodeLength
		}
		// Auto-upgrade to 8-char code for long-lived shares (> 7 days or no expiration)
		if (req.ExpireSeconds == 0 || req.ExpireSeconds > 7*24*3600) && codeLen < 8 {
			codeLen = 8
		}
		var err error
		code, err = s.generateUniqueCode(ctx, codeLen)
		if err != nil {
			return nil, err
		}
	}

	id := NewToken()
	ownerID := p.UserID
	title := strings.TrimSpace(req.Title)
	if title == "" {
		if len(items) == 1 {
			title = items[0].Name
		} else if sharePath != "" {
			title = path.Base(sharePath)
		} else if shareMount != "" && req.Kind != "dropzone" {
			title = shareMount
		} else if req.Kind == "dropzone" {
			title = "文件收集箱"
		} else if req.TextContent != "" {
			title = "文本快递"
		} else {
			title = "文件分享"
		}
	}

	var codeVal, slugVal any
	if code != "" {
		codeVal = code
	}
	if slug != "" {
		slugVal = slug
	}
	minInt := 0
	if minimal {
		minInt = 1
	}

	err := s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO shares(id, kind, code, slug, owner_id, title, text_content, mount_id, path,
				password_hash, expires_at, max_downloads, downloads, max_file_size, max_total_size,
				total_uploaded, minimal, revoked, created_ip, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, 0, ?, 0, ?, ?)
		`, id, req.Kind, codeVal, slugVal, ownerID, title, req.TextContent, shareMount, sharePath,
			pwHash, expPtr, maxDlPtr, maxFilePtr, maxTotalPtr, minInt, p.IP, now)
		if err != nil {
			return err
		}
		for i := range items {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO share_items(share_id, mount_id, path, name, size, mime, managed)
				VALUES(?, ?, ?, ?, ?, ?, 0)
			`, id, items[i].MountID, items[i].Path, items[i].Name, items[i].Size, items[i].Mime)
			if err != nil {
				return err
			}
			items[i].ID, _ = res.LastInsertId()
			items[i].ShareID = id
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	uid := ownerID
	s.db.RecordAudit(ctx, &uid, p.IP, "share.create", fmt.Sprintf("%s:%s", req.Kind, id))

	return &Share{
		ID:            id,
		Kind:          req.Kind,
		Code:          code,
		CodeFormatted: FormatCode(code),
		Slug:          slug,
		OwnerID:       &uid,
		Title:         title,
		TextContent:   req.TextContent,
		MountID:       shareMount,
		Path:          sharePath,
		HasPassword:   pwHash != "",
		ExpiresAt:     expPtr,
		MaxDownloads:  maxDlPtr,
		MaxFileSize:   maxFilePtr,
		MaxTotalSize:  maxTotalPtr,
		Minimal:       minimal,
		CreatedAt:     now,
		Items:         items,
		IsDir:         shareMount != "" && req.Kind != "dropzone",
	}, nil
}

// EnsureDirectLink idempotently returns (or creates) a permanent, passwordless single-file `link` share
// for (mountID, relPath) so right-click "copy direct link / Markdown" reuses one stable URL per file
// and automatically serves the latest file contents while remaining revocable in Share Management.
func (s *Service) EnsureDirectLink(ctx context.Context, p access.Principal, mountID, relPath string) (*Share, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	if !p.HasScope("shares") && !p.HasScope("mcp") {
		return nil, access.ErrForbidden
	}
	h, cleaned, err := s.guard.ForUser(ctx, p, mountID, relPath, access.PermShare|access.PermRead)
	if err != nil {
		return nil, err
	}
	st, err := h.Stat(ctx, cleaned)
	if err != nil {
		return nil, err
	}
	if st.IsDir {
		return nil, errors.New("direct raw link only supports files, not directories")
	}

	// Look for an existing active, permanent, passwordless, unlimited single-file link share owned by this user
	var existingID string
	err = s.db.Read.QueryRowContext(ctx, `
		SELECT s.id
		FROM shares s
		JOIN share_items si ON si.share_id = s.id
		WHERE s.kind = 'link'
		  AND s.owner_id = ?
		  AND s.revoked = 0
		  AND (s.password_hash IS NULL OR s.password_hash = '')
		  AND (s.expires_at IS NULL OR s.expires_at = 0)
		  AND (s.max_downloads IS NULL OR s.max_downloads = 0)
		  AND (s.mount_id IS NULL OR s.mount_id = '')
		  AND si.mount_id = ?
		  AND si.path = ?
		  AND si.managed = 0
		  AND (SELECT COUNT(*) FROM share_items x WHERE x.share_id = s.id) = 1
		ORDER BY s.created_at ASC
		LIMIT 1
	`, p.UserID, mountID, cleaned).Scan(&existingID)
	if err == nil && existingID != "" {
		row := s.db.Read.QueryRowContext(ctx, `
			SELECT id, kind, COALESCE(code,''), COALESCE(slug,''), owner_id, title, text_content,
			       mount_id, path, password_hash, expires_at, max_downloads, downloads,
			       max_file_size, max_total_size, total_uploaded, minimal, revoked, created_at
			FROM shares WHERE id = ?
		`, existingID)
		sh, _, scanErr := scanShareRow(row)
		if scanErr == nil {
			sh.Items, _ = s.listItems(ctx, sh.ID)
			return sh, nil
		}
	}

	return s.Create(ctx, p, CreateReq{
		Kind:    "link",
		Title:   st.Name,
		MountID: mountID,
		Path:    cleaned,
	})
}

// GuestQuotaUsed returns total managed bytes currently occupied by active guest shares.
func (s *Service) GuestQuotaUsed(ctx context.Context) int64 {
	var used int64
	_ = s.db.Read.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(si.size), 0)
		FROM share_items si
		JOIN shares s ON s.id = si.share_id
		WHERE s.owner_id IS NULL AND s.revoked = 0 AND si.managed = 1
	`).Scan(&used)
	return used
}

// CreateGuestShare creates an anonymous pickup code share when guest upload is enabled.
func (s *Service) CreateGuestShare(ctx context.Context, ip, title, textContent string, expireSec, maxDownloads int64, fileSize int64) (*Share, error) {
	return s.CreateGuestShareWithTotal(ctx, ip, title, textContent, expireSec, maxDownloads, fileSize, fileSize)
}

// CreateGuestShareWithTotal creates an anonymous pickup code share, validating maxSingleFileSize against
// guest.max_file_size and totalSize against the remaining guest.quota.
func (s *Service) CreateGuestShareWithTotal(ctx context.Context, ip, title, textContent string, expireSec, maxDownloads int64, maxSingleFileSize, totalSize int64) (*Share, error) {
	pol := s.GuestPolicy(ctx)
	if !pol.UploadEnabled {
		return nil, ErrGuestDisabled
	}
	if pol.MaxFileSize > 0 && maxSingleFileSize > pol.MaxFileSize {
		return nil, fmt.Errorf("%w: file exceeds guest max %d bytes", ErrQuotaExceeded, pol.MaxFileSize)
	}
	// Check active guest quota
	used := s.GuestQuotaUsed(ctx)
	if pol.Quota > 0 && used+totalSize > pol.Quota {
		return nil, fmt.Errorf("%w: guest total quota reached", ErrQuotaExceeded)
	}

	if expireSec <= 0 || expireSec > pol.MaxExpireSec {
		expireSec = pol.MaxExpireSec
	}
	if maxDownloads <= 0 {
		maxDownloads = 5
	}
	now := time.Now().Unix()
	exp := now + expireSec
	code, err := s.generateUniqueCode(ctx, s.cfg.Share.CodeLength)
	if err != nil {
		return nil, err
	}
	id := NewToken()
	if strings.TrimSpace(title) == "" {
		title = "访客快传"
	}
	_, err = s.db.WriteExec(ctx, `
		INSERT INTO shares(id, kind, code, owner_id, title, text_content, expires_at, max_downloads, downloads, minimal, revoked, created_ip, created_at)
		VALUES(?, 'code', ?, NULL, ?, ?, ?, ?, 0, 1, 0, ?, ?)
	`, id, code, title, textContent, exp, maxDownloads, ip, now)
	if err != nil {
		return nil, err
	}
	s.db.RecordAudit(ctx, nil, ip, "guest.send", id)
	return &Share{
		ID:            id,
		Kind:          "code",
		Code:          code,
		CodeFormatted: FormatCode(code),
		Title:         title,
		TextContent:   textContent,
		ExpiresAt:     &exp,
		MaxDownloads:  &maxDownloads,
		CreatedAt:     now,
	}, nil
}

// AddManagedFile saves a stream into store/shares/<shareID>/ and records a share_items row.
func (s *Service) AddManagedFile(ctx context.Context, shareID, filename string, size int64, r io.Reader) (*ShareItem, error) {
	base := path.Base(strings.ReplaceAll(filename, `\`, "/"))
	cleanName, err := vfs.CleanRel(base)
	if err != nil || cleanName == "" {
		return nil, vfs.ErrInvalidPath
	}
	h, err := s.guard.ForManaged(ctx, "shares/"+shareID, access.PermAll)
	if err != nil {
		return nil, err
	}
	wc, err := h.Create(ctx, cleanName, size)
	if err != nil {
		return nil, err
	}
	written, err := vfs.CopyBuffered(wc, r)
	cerr := wc.Close()
	if err != nil {
		return nil, err
	}
	if cerr != nil {
		return nil, cerr
	}
	return s.RecordManagedItem(ctx, shareID, "shares/"+shareID+"/"+cleanName, cleanName, written)
}

func (s *Service) RecordManagedItem(ctx context.Context, shareID, storeRelPath, displayName string, size int64) (*ShareItem, error) {
	m := vfs.GuessMime(displayName)
	res, err := s.db.WriteExec(ctx, `
		INSERT INTO share_items(share_id, mount_id, path, name, size, mime, managed)
		VALUES(?, ?, ?, ?, ?, ?, 1)
	`, shareID, access.ManagedMountID, storeRelPath, displayName, size, m)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &ShareItem{
		ID:      id,
		ShareID: shareID,
		MountID: access.ManagedMountID,
		Path:    storeRelPath,
		Name:    displayName,
		Size:    size,
		Mime:    m,
		Managed: true,
	}, nil
}

func (s *Service) generateUniqueCode(ctx context.Context, length int) (string, error) {
	for i := 0; i < 16; i++ {
		c := NewCode(length)
		var exists int
		err := s.db.Read.QueryRowContext(ctx, "SELECT 1 FROM shares WHERE code = ?", c).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return c, nil
		}
	}
	return "", errors.New("failed to generate unique pickup code")
}

// LookupPublic loads public metadata for a share token, slug, or pickup code.
// If password-protected and unlockCookie is not valid, hides sensitive content and sets Locked=true.
func (s *Service) LookupPublic(ctx context.Context, tokenOrCode, unlockCookie string) (*Share, error) {
	normCode := NormalizeCode(tokenOrCode)
	row := s.db.Read.QueryRowContext(ctx, `
		SELECT id, kind, COALESCE(code,''), COALESCE(slug,''), owner_id, title, text_content,
		       mount_id, path, password_hash, expires_at, max_downloads, downloads,
		       max_file_size, max_total_size, total_uploaded, minimal, revoked, created_at
		FROM shares
		WHERE id = ? OR slug = ? OR code = ?
		LIMIT 1
	`, tokenOrCode, tokenOrCode, normCode)

	sh, pwHash, err := scanShareRow(row)
	if err != nil {
		return nil, err
	}
	if sh.Revoked {
		return nil, ErrNotFound
	}
	now := time.Now().Unix()
	if sh.ExpiresAt != nil && *sh.ExpiresAt > 0 && *sh.ExpiresAt <= now {
		return nil, ErrExpired
	}
	if sh.Kind != "dropzone" && sh.MaxDownloads != nil && *sh.MaxDownloads > 0 && sh.Downloads >= *sh.MaxDownloads {
		return nil, ErrExpired
	}

	if pwHash != "" && !s.authSvc.VerifyShareUnlock(sh.ID, unlockCookie) {
		// Return minimal public shell indicating password required
		return &Share{
			ID:           sh.ID,
			Kind:         sh.Kind,
			Title:        sh.Title,
			HasPassword:  true,
			Locked:       true,
			ExpiresAt:    sh.ExpiresAt,
			MaxDownloads: sh.MaxDownloads,
			Downloads:    sh.Downloads,
			Minimal:      sh.Minimal,
			CreatedAt:    sh.CreatedAt,
		}, nil
	}

	if sh.Kind != "dropzone" {
		items, err := s.listItems(ctx, sh.ID)
		if err != nil {
			return nil, err
		}
		// Strip internal paths from public API response
		for i := range items {
			items[i].MountID = ""
			items[i].Path = ""
		}
		sh.Items = items
	} else {
		// Dropzone NEVER exposes mount_id, path, text_content, or existing files!
		sh.TextContent = ""
		sh.Items = nil
	}
	sh.IsDir = sh.MountID != "" && sh.Kind != "dropzone"
	sh.MountID = ""
	sh.Path = ""
	return sh, nil
}

// Unlock verifies the share password and returns a signed HMAC unlock value.
func (s *Service) Unlock(ctx context.Context, tokenOrCode, password string) (shareID, unlockSig string, err error) {
	normCode := NormalizeCode(tokenOrCode)
	var id, pwHash string
	var revoked int
	err = s.db.Read.QueryRowContext(ctx,
		"SELECT id, password_hash, revoked FROM shares WHERE id = ? OR slug = ? OR code = ? LIMIT 1",
		tokenOrCode, tokenOrCode, normCode,
	).Scan(&id, &pwHash, &revoked)
	if errors.Is(err, sql.ErrNoRows) || revoked != 0 {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if pwHash == "" {
		return id, s.authSvc.SignShareUnlock(id), nil
	}
	if !auth.VerifyPassword(password, pwHash) {
		return "", "", ErrBadPassword
	}
	return id, s.authSvc.SignShareUnlock(id), nil
}

// ConsumeDownload atomically increments the download counter only if the share is still valid
// and under max_downloads. Safe under arbitrary concurrency!
func (s *Service) ConsumeDownload(ctx context.Context, shareID string) (int64, error) {
	now := time.Now().Unix()
	var newCount int64
	err := s.db.WriteQueryRow(ctx, func(row *sql.Row) error {
		return row.Scan(&newCount)
	}, `
		UPDATE shares
		SET downloads = downloads + 1
		WHERE id = ?
		  AND revoked = 0
		  AND kind IN ('code', 'link')
		  AND (expires_at IS NULL OR expires_at = 0 OR expires_at > ?)
		  AND (max_downloads IS NULL OR max_downloads = 0 OR downloads < max_downloads)
		RETURNING downloads
	`, shareID, now)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrExpired
	}
	return newCount, err
}

type ListSharesOpts struct {
	Kind   string // "" | "code" | "link" | "dropzone"
	Query  string
	Limit  int
	Offset int
}

func (s *Service) ListShares(ctx context.Context, userID int64, isAdmin bool) ([]Share, error) {
	list, _, _, err := s.ListSharesPaged(ctx, userID, isAdmin, ListSharesOpts{Limit: 200})
	return list, err
}

func (s *Service) ListSharesPaged(ctx context.Context, userID int64, isAdmin bool, opts ListSharesOpts) ([]Share, int, bool, error) {
	limit := opts.Limit
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}

	where := " WHERE 1=1"
	var args []any
	if !isAdmin {
		where += " AND owner_id = ?"
		args = append(args, userID)
	}
	if opts.Kind == "code" || opts.Kind == "link" || opts.Kind == "dropzone" {
		where += " AND kind = ?"
		args = append(args, opts.Kind)
	}
	if kw := strings.TrimSpace(opts.Query); kw != "" {
		like := "%" + kw + "%"
		where += ` AND (title LIKE ? OR COALESCE(slug,'') LIKE ? OR COALESCE(code,'') LIKE ? OR path LIKE ?
			OR EXISTS (SELECT 1 FROM share_items si WHERE si.share_id = shares.id AND (si.name LIKE ? OR si.path LIKE ?)))`
		args = append(args, like, like, like, like, like, like)
	}

	var total int
	if err := s.db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM shares"+where, args...).Scan(&total); err != nil {
		return nil, 0, false, err
	}

	q := `
		SELECT id, kind, COALESCE(code,''), COALESCE(slug,''), owner_id, title, text_content,
		       mount_id, path, password_hash, expires_at, max_downloads, downloads,
		       max_file_size, max_total_size, total_uploaded, minimal, revoked, created_at
		FROM shares
	` + where + " ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?"
	qArgs := append(append([]any{}, args...), limit+1, offset)

	rows, err := s.db.Read.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	var out []Share
	for rows.Next() {
		sh, _, err := scanShareRows(rows)
		if err != nil {
			return nil, 0, false, err
		}
		sh.Items, _ = s.listItems(ctx, sh.ID)
		sh.IsDir = sh.MountID != "" && sh.Kind != "dropzone"
		out = append(out, *sh)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, total, hasMore, nil
}

// CheckOwner verifies shareID exists and is owned by userID (or caller is admin).
func (s *Service) CheckOwner(ctx context.Context, shareID string, userID int64, isAdmin bool) error {
	var ownerID sql.NullInt64
	if err := s.db.Read.QueryRowContext(ctx, "SELECT owner_id FROM shares WHERE id = ?", shareID).Scan(&ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if !isAdmin && (!ownerID.Valid || ownerID.Int64 != userID) {
		return access.ErrForbidden
	}
	return nil
}

func (s *Service) UpdateShare(ctx context.Context, shareID string, userID int64, isAdmin bool, title *string, slug *string, revoked *bool, maxDownloads *int64) error {
	if err := s.CheckOwner(ctx, shareID, userID, isAdmin); err != nil {
		return err
	}
	if title != nil {
		if _, err := s.db.WriteExec(ctx, "UPDATE shares SET title = ? WHERE id = ?", *title, shareID); err != nil {
			return err
		}
	}
	if slug != nil {
		trimmed := strings.TrimSpace(*slug)
		var slugVal any
		if trimmed != "" {
			if !isValidSlug(trimmed) {
				return ErrInvalidSlug
			}
			slugVal = trimmed
		}
		if _, err := s.db.WriteExec(ctx, "UPDATE shares SET slug = ? WHERE id = ?", slugVal, shareID); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique") {
				return errors.New("自定义别名已被占用")
			}
			return err
		}
	}
	if revoked != nil {
		rv := 0
		if *revoked {
			rv = 1
		}
		if _, err := s.db.WriteExec(ctx, "UPDATE shares SET revoked = ? WHERE id = ?", rv, shareID); err != nil {
			return err
		}
	}
	if maxDownloads != nil {
		if _, err := s.db.WriteExec(ctx, "UPDATE shares SET max_downloads = ? WHERE id = ?", *maxDownloads, shareID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) DeleteShare(ctx context.Context, shareID string, userID int64, isAdmin bool) error {
	if err := s.CheckOwner(ctx, shareID, userID, isAdmin); err != nil {
		return err
	}
	s.cleanupManagedFiles(ctx, shareID)
	_, err := s.db.WriteExec(ctx, "DELETE FROM shares WHERE id = ?", shareID)
	return err
}

func (s *Service) cleanupManagedFiles(ctx context.Context, shareID string) {
	if h, err := s.guard.ForManaged(ctx, "shares", access.PermAll); err == nil {
		_ = h.Remove(ctx, shareID, true)
	}
}

// CleanExpired deletes expired or download-exhausted shares and their managed files.
func (s *Service) CleanExpired(ctx context.Context) (int, error) {
	now := time.Now().Unix()
	rows, err := s.db.Read.QueryContext(ctx, `
		SELECT id FROM shares
		WHERE (expires_at IS NOT NULL AND expires_at > 0 AND expires_at <= ?)
		   OR (kind IN ('code', 'link') AND max_downloads IS NOT NULL AND max_downloads > 0 AND downloads >= max_downloads)
	`, now)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()

	for _, id := range ids {
		s.cleanupManagedFiles(ctx, id)
		_, _ = s.db.WriteExec(ctx, "DELETE FROM shares WHERE id = ?", id)
	}
	return len(ids), nil
}

func (s *Service) listItems(ctx context.Context, shareID string) ([]ShareItem, error) {
	rows, err := s.db.Read.QueryContext(ctx,
		"SELECT id, share_id, mount_id, path, name, size, mime, managed FROM share_items WHERE share_id = ? ORDER BY id ASC",
		shareID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShareItem
	for rows.Next() {
		var it ShareItem
		var managed int
		if err := rows.Scan(&it.ID, &it.ShareID, &it.MountID, &it.Path, &it.Name, &it.Size, &it.Mime, &managed); err != nil {
			return nil, err
		}
		it.Managed = managed != 0
		out = append(out, it)
	}
	return out, rows.Err()
}

// --- Unified Inbox ---

func (s *Service) AddInboxItem(ctx context.Context, item InboxItem) (*InboxItem, error) {
	now := time.Now().Unix()
	if item.Name == "" {
		item.Name = path.Base(item.Path)
	}
	if item.Mime == "" {
		item.Mime = vfs.GuessMime(item.Name)
	}
	var owner any
	if item.OwnerID != nil {
		owner = *item.OwnerID
	}
	res, err := s.db.WriteExec(ctx, `
		INSERT INTO inbox(source, share_id, sender, note, mount_id, path, name, size, mime, owner_id, read, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)
	`, item.Source, item.ShareID, item.Sender, item.Note, item.MountID, item.Path, item.Name, item.Size, item.Mime, owner, now)
	if err != nil {
		return nil, err
	}
	item.ID, _ = res.LastInsertId()
	item.CreatedAt = now
	if item.ShareID != "" && item.Source == "dropzone" {
		_, _ = s.db.WriteExec(ctx, "UPDATE shares SET total_uploaded = total_uploaded + ? WHERE id = ?", item.Size, item.ShareID)
	}
	return &item, nil
}

type ListInboxOpts struct {
	Source string
	Query  string
	Limit  int
	Offset int
}

func (s *Service) ListInbox(ctx context.Context, userID int64, isAdmin bool, sourceFilter string) ([]InboxItem, error) {
	items, _, _, err := s.ListInboxPaged(ctx, userID, isAdmin, ListInboxOpts{Source: sourceFilter, Limit: 200})
	return items, err
}

func (s *Service) ListInboxPaged(ctx context.Context, userID int64, isAdmin bool, opts ListInboxOpts) ([]InboxItem, int, bool, error) {
	limit := opts.Limit
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}

	where := " WHERE 1=1"
	var args []any
	if !isAdmin {
		where += " AND (owner_id = ? OR owner_id IS NULL)"
		args = append(args, userID)
	}
	if opts.Source != "" {
		where += " AND source = ?"
		args = append(args, opts.Source)
	}
	if kw := strings.TrimSpace(opts.Query); kw != "" {
		like := "%" + kw + "%"
		where += " AND (name LIKE ? OR sender LIKE ? OR note LIKE ?)"
		args = append(args, like, like, like)
	}

	var total int
	if err := s.db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM inbox"+where, args...).Scan(&total); err != nil {
		return nil, 0, false, err
	}

	q := `
		SELECT id, source, share_id, sender, note, mount_id, path, name, size, mime, owner_id, read, created_at
		FROM inbox
	` + where + " ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?"
	qArgs := append(append([]any{}, args...), limit+1, offset)

	rows, err := s.db.Read.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	var out []InboxItem
	for rows.Next() {
		var it InboxItem
		var owner sql.NullInt64
		var read int
		if err := rows.Scan(&it.ID, &it.Source, &it.ShareID, &it.Sender, &it.Note, &it.MountID, &it.Path, &it.Name, &it.Size, &it.Mime, &owner, &read, &it.CreatedAt); err != nil {
			return nil, 0, false, err
		}
		if owner.Valid {
			v := owner.Int64
			it.OwnerID = &v
		}
		it.Read = read != 0
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, total, hasMore, nil
}

func (s *Service) GetInboxItem(ctx context.Context, id int64, userID int64, isAdmin bool) (*InboxItem, error) {
	var it InboxItem
	var owner sql.NullInt64
	var read int
	err := s.db.Read.QueryRowContext(ctx, `
		SELECT id, source, share_id, sender, note, mount_id, path, name, size, mime, owner_id, read, created_at
		FROM inbox WHERE id = ?
	`, id).Scan(&it.ID, &it.Source, &it.ShareID, &it.Sender, &it.Note, &it.MountID, &it.Path, &it.Name, &it.Size, &it.Mime, &owner, &read, &it.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if owner.Valid {
		v := owner.Int64
		it.OwnerID = &v
	}
	if !isAdmin && it.OwnerID != nil && *it.OwnerID != userID {
		return nil, access.ErrForbidden
	}
	it.Read = read != 0
	return &it, nil
}

func (s *Service) UnreadInboxCount(ctx context.Context, userID int64, isAdmin bool) int {
	var n int
	if isAdmin {
		_ = s.db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM inbox WHERE read = 0").Scan(&n)
	} else {
		_ = s.db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM inbox WHERE read = 0 AND (owner_id = ? OR owner_id IS NULL)", userID).Scan(&n)
	}
	return n
}

func (s *Service) MarkInboxRead(ctx context.Context, id, userID int64, isAdmin bool) error {
	if _, err := s.GetInboxItem(ctx, id, userID, isAdmin); err != nil {
		return err
	}
	_, err := s.db.WriteExec(ctx, "UPDATE inbox SET read = 1 WHERE id = ?", id)
	return err
}

func (s *Service) DeleteInboxItem(ctx context.Context, id, userID int64, isAdmin bool) error {
	it, err := s.GetInboxItem(ctx, id, userID, isAdmin)
	if err != nil {
		return err
	}
	if _, err := s.db.WriteExec(ctx, "DELETE FROM inbox WHERE id = ?", id); err != nil {
		return err
	}
	if it.MountID == access.ManagedMountID && s.guard != nil {
		if cleaned, cerr := vfs.CleanRel(it.Path); cerr == nil &&
			(strings.HasPrefix(cleaned, "inbox/localsend/") || strings.HasPrefix(cleaned, "inbox/drops/")) {
			var inboxRefs, memoRefs int
			_ = s.db.Read.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM inbox WHERE mount_id = ? AND path = ?",
				access.ManagedMountID, cleaned,
			).Scan(&inboxRefs)
			_ = s.db.Read.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM memo_attachments WHERE mount_id = ? AND path = ?",
				access.ManagedMountID, cleaned,
			).Scan(&memoRefs)
			if inboxRefs == 0 && memoRefs == 0 {
				if h, herr := s.guard.ForManaged(ctx, "", access.PermDelete); herr == nil {
					_ = h.Remove(ctx, cleaned, false)
				}
			}
		}
	}
	return nil
}

// ArchiveInboxItem copies an inbox item into any authorized mount/dir and marks it read.
func (s *Service) ArchiveInboxItem(ctx context.Context, p access.Principal, id int64, destMount, destDir string) (string, error) {
	it, err := s.GetInboxItem(ctx, id, p.UserID, p.IsAdmin())
	if err != nil {
		return "", err
	}
	// Open source through Guard
	var srcHandle *access.Handle
	var srcRel string
	if it.MountID == access.ManagedMountID {
		srcHandle, err = s.guard.ForManaged(ctx, "", access.PermRead)
		srcRel = it.Path
	} else {
		srcHandle, srcRel, err = s.guard.ForUser(ctx, p, it.MountID, it.Path, access.PermRead)
	}
	if err != nil {
		return "", err
	}

	destPath := it.Name
	if strings.Trim(destDir, "/") != "" {
		destPath = strings.Trim(destDir, "/") + "/" + it.Name
	}
	dstHandle, dstRel, err := s.guard.ForUser(ctx, p, destMount, destPath, access.PermWrite)
	if err != nil {
		return "", err
	}

	rc, err := srcHandle.Open(ctx, srcRel)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	wc, err := dstHandle.Create(ctx, dstRel, it.Size)
	if err != nil {
		return "", err
	}
	if _, err := vfs.CopyBuffered(wc, rc); err != nil {
		_ = wc.Close()
		return "", err
	}
	if err := wc.Close(); err != nil {
		return "", err
	}
	_, _ = s.db.WriteExec(ctx, "UPDATE inbox SET read = 1 WHERE id = ?", id)
	return dstRel, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanShareRow(row *sql.Row) (*Share, string, error) {
	sh, pw, err := scanShareCommon(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return sh, pw, err
}

func scanShareRows(rows *sql.Rows) (*Share, string, error) {
	return scanShareCommon(rows)
}

func scanShareCommon(sc rowScanner) (*Share, string, error) {
	var (
		sh           Share
		ownerID      sql.NullInt64
		pwHash       string
		expiresAt    sql.NullInt64
		maxDownloads sql.NullInt64
		maxFileSize  sql.NullInt64
		maxTotalSize sql.NullInt64
		minimal      int
		revoked      int
	)
	if err := sc.Scan(
		&sh.ID, &sh.Kind, &sh.Code, &sh.Slug, &ownerID, &sh.Title, &sh.TextContent,
		&sh.MountID, &sh.Path, &pwHash, &expiresAt, &maxDownloads, &sh.Downloads,
		&maxFileSize, &maxTotalSize, &sh.TotalUploaded, &minimal, &revoked, &sh.CreatedAt,
	); err != nil {
		return nil, "", err
	}
	if ownerID.Valid {
		v := ownerID.Int64
		sh.OwnerID = &v
	}
	if expiresAt.Valid {
		v := expiresAt.Int64
		sh.ExpiresAt = &v
	}
	if maxDownloads.Valid {
		v := maxDownloads.Int64
		sh.MaxDownloads = &v
	}
	if maxFileSize.Valid {
		v := maxFileSize.Int64
		sh.MaxFileSize = &v
	}
	if maxTotalSize.Valid {
		v := maxTotalSize.Int64
		sh.MaxTotalSize = &v
	}
	sh.HasPassword = pwHash != ""
	sh.Minimal = minimal != 0
	sh.Revoked = revoked != 0
	if sh.Code != "" {
		sh.CodeFormatted = FormatCode(sh.Code)
	}
	return &sh, pwHash, nil
}
