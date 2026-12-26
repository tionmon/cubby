package trash

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	DefaultTTLDays = 30
	maxCopyDepth   = 32
	trashSubroot   = "trash"
)

var (
	ErrNotFound = errors.New("trash: item not found")
)

// TrashItem represents a soft-deleted file or directory stored in managed trash storage.
type TrashItem struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"user_id"`
	MountID   string `json:"mount_id"`
	OrigPath  string `json:"orig_path"`
	Name      string `json:"name"`
	IsDir     bool   `json:"is_dir"`
	Size      int64  `json:"size"`
	Mime      string `json:"mime"`
	DeletedAt int64  `json:"deleted_at"`
	ExpiresAt int64  `json:"expires_at"`
	trashKey  string
}

// Service manages soft-deletion, listing, restoration, permanent removal, and TTL pruning.
type Service struct {
	db      *store.DB
	guard   *access.Guard
	ttlDays int

	inflightMu sync.Mutex
	inflight   map[int64]struct{}
}

// New constructs a Trash service backed by db and access.Guard.
// If ttlDays <= 0, DefaultTTLDays (30) is used.
func New(db *store.DB, guard *access.Guard, ttlDays int) *Service {
	if ttlDays <= 0 {
		ttlDays = DefaultTTLDays
	}
	return &Service{
		db:       db,
		guard:    guard,
		ttlDays:  ttlDays,
		inflight: make(map[int64]struct{}),
	}
}

func (s *Service) tryLockItem(id int64) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if _, busy := s.inflight[id]; busy {
		return false
	}
	s.inflight[id] = struct{}{}
	return true
}

func (s *Service) unlockItem(id int64) {
	s.inflightMu.Lock()
	delete(s.inflight, id)
	s.inflightMu.Unlock()
}

// MoveToTrash copies a file or directory into managed trash storage, records metadata in SQLite,
// and then deletes the original. If removing the original fails, both the trash copy and DB row are rolled back.
func (s *Service) MoveToTrash(ctx context.Context, p access.Principal, mountID, relPath string) (*TrashItem, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	h, cleaned, err := s.guard.ForUser(ctx, p, mountID, relPath, access.PermDelete|access.PermRead)
	if err != nil {
		return nil, err
	}
	if cleaned == "" {
		return nil, fmt.Errorf("%w: cannot trash mount root", vfs.ErrInvalidPath)
	}

	st, err := h.Stat(ctx, cleaned)
	if err != nil {
		return nil, err
	}
	name := st.Name
	if name == "" || name == "/" || name == "." {
		name = path.Base(cleaned)
	}

	trashH, err := s.guard.ForManaged(ctx, trashSubroot, access.PermAll)
	if err != nil {
		return nil, err
	}

	trashKey := fmt.Sprintf("%s_%s", randomHex(8), sanitizeName(name))
	totalSize, err := copyHandle(ctx, h, cleaned, trashH, trashKey, st.IsDir, st.Size, 0)
	if err != nil {
		_ = trashH.Remove(context.WithoutCancel(ctx), trashKey, true)
		return nil, err
	}

	now := time.Now().Unix()
	expiresAt := now + int64(s.ttlDays)*86400
	isDirInt := 0
	mime := st.Mime
	if st.IsDir {
		isDirInt = 1
		mime = ""
	} else if mime == "" {
		mime = vfs.GuessMime(name)
	}

	res, err := s.db.WriteExec(ctx, `
		INSERT INTO trash_items(user_id, mount_id, orig_path, name, is_dir, size, mime, trash_key, deleted_at, expires_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, p.UserID, mountID, cleaned, name, isDirInt, totalSize, mime, trashKey, now, expiresAt)
	if err != nil {
		_ = trashH.Remove(context.WithoutCancel(ctx), trashKey, true)
		return nil, err
	}
	id, _ := res.LastInsertId()

	if err := h.Remove(ctx, cleaned, true); err != nil {
		cleanupCtx := context.WithoutCancel(ctx)
		_, _ = s.db.WriteExec(cleanupCtx, "DELETE FROM trash_items WHERE id = ?", id)
		_ = trashH.Remove(cleanupCtx, trashKey, true)
		return nil, err
	}

	return &TrashItem{
		ID:        id,
		UserID:    p.UserID,
		MountID:   mountID,
		OrigPath:  cleaned,
		Name:      name,
		IsDir:     st.IsDir,
		Size:      totalSize,
		Mime:      mime,
		DeletedAt: now,
		ExpiresAt: expiresAt,
		trashKey:  trashKey,
	}, nil
}

// List returns trash items ordered by deleted_at DESC, id DESC.
// Admins see all items; non-admins see only their own items.
func (s *Service) List(ctx context.Context, p access.Principal, limit, offset int) ([]TrashItem, int, bool, error) {
	if p.IsAnonymous {
		return nil, 0, false, access.ErrUnauthenticated
	}
	if !p.HasScope("files:read") && !p.HasScope("mcp") {
		return nil, 0, false, access.ErrForbidden
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	var (
		total     int
		countSQL  string
		listSQL   string
		countArgs []any
		listArgs  []any
	)
	if p.IsAdmin() {
		countSQL = "SELECT COUNT(*) FROM trash_items"
		listSQL = `
			SELECT id, user_id, mount_id, orig_path, name, is_dir, size, mime, trash_key, deleted_at, expires_at
			FROM trash_items
			ORDER BY deleted_at DESC, id DESC
			LIMIT ? OFFSET ?
		`
		listArgs = []any{limit, offset}
	} else {
		countSQL = "SELECT COUNT(*) FROM trash_items WHERE user_id = ?"
		countArgs = []any{p.UserID}
		listSQL = `
			SELECT id, user_id, mount_id, orig_path, name, is_dir, size, mime, trash_key, deleted_at, expires_at
			FROM trash_items
			WHERE user_id = ?
			ORDER BY deleted_at DESC, id DESC
			LIMIT ? OFFSET ?
		`
		listArgs = []any{p.UserID, limit, offset}
	}

	if err := s.db.Read.QueryRowContext(ctx, countSQL, countArgs...).Scan(&total); err != nil {
		return nil, 0, false, err
	}

	rows, err := s.db.Read.QueryContext(ctx, listSQL, listArgs...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()

	items := make([]TrashItem, 0, min(limit, total))
	for rows.Next() {
		it, err := scanTrashItem(rows)
		if err != nil {
			return nil, 0, false, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}

	hasMore := offset+len(items) < total
	return items, total, hasMore, nil
}

// Restore copies a trashed item back to its original mount and path (choosing a non-colliding
// name if the destination already exists), then deletes the managed trash copy and DB row.
func (s *Service) Restore(ctx context.Context, p access.Principal, id int64) (mountID, restoredPath string, err error) {
	if p.IsAnonymous {
		return "", "", access.ErrUnauthenticated
	}
	if !s.tryLockItem(id) {
		return "", "", ErrNotFound
	}
	defer s.unlockItem(id)

	item, err := s.getByID(ctx, id)
	if err != nil {
		return "", "", err
	}
	if !p.IsAdmin() && item.UserID != p.UserID {
		return "", "", access.ErrForbidden
	}

	origPath, err := vfs.CleanRel(item.OrigPath)
	if err != nil || origPath == "" {
		return "", "", vfs.ErrInvalidPath
	}

	parentDir := path.Dir(origPath)
	if parentDir == "." || parentDir == "/" {
		parentDir = ""
	}

	dstH, _, err := s.guard.ForUser(ctx, p, item.MountID, parentDir, access.PermWrite)
	if err != nil {
		return "", "", err
	}

	// Ensure parent directories exist segment by segment.
	if parentDir != "" {
		segs := strings.Split(parentDir, "/")
		cur := ""
		for _, seg := range segs {
			if cur == "" {
				cur = seg
			} else {
				cur += "/" + seg
			}
			if mkErr := dstH.Mkdir(ctx, cur); mkErr != nil && !errors.Is(mkErr, vfs.ErrExist) {
				return "", "", mkErr
			}
		}
	}

	targetPath, err := pickRestorePath(ctx, dstH, origPath, item.IsDir)
	if err != nil {
		return "", "", err
	}
	// Verify write permission on the resolved destination path itself (catches narrower ACL denies).
	if _, _, err := s.guard.ForUser(ctx, p, item.MountID, targetPath, access.PermWrite); err != nil {
		return "", "", err
	}

	trashH, err := s.guard.ForManaged(ctx, trashSubroot, access.PermAll)
	if err != nil {
		return "", "", err
	}
	trashStat, err := trashH.Stat(ctx, item.trashKey)
	if err != nil {
		return "", "", err
	}

	if _, err := copyHandle(ctx, trashH, item.trashKey, dstH, targetPath, trashStat.IsDir, trashStat.Size, 0); err != nil {
		if !trashStat.IsDir {
			_ = dstH.RollbackCreate(context.WithoutCancel(ctx), targetPath)
		}
		return "", "", err
	}

	cleanupCtx := context.WithoutCancel(ctx)
	if _, err := s.db.WriteExec(cleanupCtx, "DELETE FROM trash_items WHERE id = ?", id); err != nil {
		return "", "", err
	}
	_ = trashH.Remove(cleanupCtx, item.trashKey, true)

	return item.MountID, targetPath, nil
}

// DeletePermanent removes a single trash item's stored payload and DB record permanently.
func (s *Service) DeletePermanent(ctx context.Context, p access.Principal, id int64) error {
	if p.IsAnonymous {
		return access.ErrUnauthenticated
	}
	if !p.HasScope("files:write") {
		return access.ErrForbidden
	}
	if !s.tryLockItem(id) {
		return ErrNotFound
	}
	defer s.unlockItem(id)

	item, err := s.getByID(ctx, id)
	if err != nil {
		return err
	}
	if !p.IsAdmin() && item.UserID != p.UserID {
		return access.ErrForbidden
	}

	trashH, err := s.guard.ForManaged(ctx, trashSubroot, access.PermDelete)
	if err != nil {
		return err
	}
	if err := trashH.Remove(ctx, item.trashKey, true); err != nil && !errors.Is(err, vfs.ErrNotFound) {
		return err
	}
	_, err = s.db.WriteExec(ctx, "DELETE FROM trash_items WHERE id = ?", id)
	return err
}

// Empty permanently deletes all trash items owned by p (or all items if p is admin).
func (s *Service) Empty(ctx context.Context, p access.Principal) (int, error) {
	if p.IsAnonymous {
		return 0, access.ErrUnauthenticated
	}
	if !p.HasScope("files:write") {
		return 0, access.ErrForbidden
	}

	var (
		query string
		args  []any
	)
	if p.IsAdmin() {
		query = "SELECT id, trash_key FROM trash_items"
	} else {
		query = "SELECT id, trash_key FROM trash_items WHERE user_id = ?"
		args = []any{p.UserID}
	}
	return s.deleteMatching(ctx, query, args...)
}

// PruneExpired permanently deletes all trash items whose expires_at <= now.
func (s *Service) PruneExpired(ctx context.Context) (int, error) {
	now := time.Now().Unix()
	return s.deleteMatching(ctx, "SELECT id, trash_key FROM trash_items WHERE expires_at <= ?", now)
}

func (s *Service) deleteMatching(ctx context.Context, query string, args ...any) (int, error) {
	type trashRef struct {
		id  int64
		key string
	}
	rows, err := s.db.Read.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	var refs []trashRef
	for rows.Next() {
		var r trashRef
		if err := rows.Scan(&r.id, &r.key); err != nil {
			_ = rows.Close()
			return 0, err
		}
		refs = append(refs, r)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(refs) == 0 {
		return 0, nil
	}

	trashH, err := s.guard.ForManaged(ctx, trashSubroot, access.PermDelete)
	if err != nil {
		return 0, err
	}

	var deletedIDs []int64
	for _, r := range refs {
		if err := ctx.Err(); err != nil {
			break
		}
		if !s.tryLockItem(r.id) {
			continue
		}
		rmErr := trashH.Remove(ctx, r.key, true)
		if rmErr == nil || errors.Is(rmErr, vfs.ErrNotFound) {
			deletedIDs = append(deletedIDs, r.id)
		}
		s.unlockItem(r.id)
	}
	if len(deletedIDs) == 0 {
		return 0, ctx.Err()
	}

	deleted := 0
	err = s.db.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(context.WithoutCancel(ctx), "DELETE FROM trash_items WHERE id = ?")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, id := range deletedIDs {
			res, err := stmt.ExecContext(context.WithoutCancel(ctx), id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				deleted += int(n)
			}
		}
		return nil
	})
	return deleted, err
}

func (s *Service) getByID(ctx context.Context, id int64) (*TrashItem, error) {
	row := s.db.Read.QueryRowContext(ctx, `
		SELECT id, user_id, mount_id, orig_path, name, is_dir, size, mime, trash_key, deleted_at, expires_at
		FROM trash_items
		WHERE id = ?
	`, id)
	it, err := scanTrashItem(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &it, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTrashItem(sc rowScanner) (TrashItem, error) {
	var (
		it    TrashItem
		uid   sql.NullInt64
		isDir int
	)
	if err := sc.Scan(
		&it.ID, &uid, &it.MountID, &it.OrigPath, &it.Name,
		&isDir, &it.Size, &it.Mime, &it.trashKey, &it.DeletedAt, &it.ExpiresAt,
	); err != nil {
		return TrashItem{}, err
	}
	if uid.Valid {
		it.UserID = uid.Int64
	}
	it.IsDir = isDir != 0
	return it, nil
}

func copyHandle(ctx context.Context, srcH *access.Handle, srcPath string, dstH *access.Handle, dstPath string, isDir bool, size int64, depth int) (int64, error) {
	if depth > maxCopyDepth {
		return 0, fmt.Errorf("%w: directory depth exceeds %d", vfs.ErrInvalidPath, maxCopyDepth)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !isDir {
		rc, err := srcH.Open(ctx, srcPath)
		if err != nil {
			return 0, err
		}
		defer rc.Close()

		wc, err := dstH.Create(ctx, dstPath, size)
		if err != nil {
			return 0, err
		}
		n, err := vfs.CopyBuffered(wc, rc)
		if err != nil {
			_ = wc.Close()
			return 0, err
		}
		if err := wc.Close(); err != nil {
			return 0, err
		}
		return n, nil
	}

	if err := dstH.Mkdir(ctx, dstPath); err != nil && !errors.Is(err, vfs.ErrExist) {
		return 0, err
	}

	var total int64
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		entries, next, err := srcH.List(ctx, srcPath, cursor, 500)
		if err != nil {
			return total, err
		}
		for _, e := range entries {
			if e.IsSymlink && e.IsDir {
				continue
			}
			childDst := dstPath + "/" + e.Name
			n, err := copyHandle(ctx, srcH, e.Path, dstH, childDst, e.IsDir, e.Size, depth+1)
			if err != nil {
				return total, err
			}
			total += n
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return total, nil
}

func pickRestorePath(ctx context.Context, dstH *access.Handle, origPath string, isDir bool) (string, error) {
	exists, err := pathExists(ctx, dstH, origPath)
	if err != nil {
		return "", err
	}
	if !exists {
		return origPath, nil
	}

	dir := path.Dir(origPath)
	base := path.Base(origPath)
	stem := base
	ext := ""
	if !isDir {
		if e := path.Ext(base); e != "" && len(e) < len(base) {
			ext = e
			stem = strings.TrimSuffix(base, e)
		}
	}

	build := func(suffix string) string {
		name := stem + suffix + ext
		if dir == "." || dir == "/" || dir == "" {
			return name
		}
		return dir + "/" + name
	}

	candidate := build(" (restored)")
	exists, err = pathExists(ctx, dstH, candidate)
	if err != nil {
		return "", err
	}
	if !exists {
		return candidate, nil
	}

	for i := 2; i <= 1000; i++ {
		candidate = build(fmt.Sprintf(" (restored %d)", i))
		exists, err = pathExists(ctx, dstH, candidate)
		if err != nil {
			return "", err
		}
		if !exists {
			return candidate, nil
		}
	}
	return build(" (restored " + randomHex(4) + ")"), nil
}

func pathExists(ctx context.Context, h *access.Handle, rel string) (bool, error) {
	_, err := h.Stat(ctx, rel)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, vfs.ErrNotFound) {
		return false, nil
	}
	if errors.Is(err, access.ErrForbidden) {
		if !h.Perm().Has(access.PermRead) {
			// Write-only principal cannot stat; proceed and let Create/Mkdir enforce PermWrite.
			return false, nil
		}
		return false, access.ErrForbidden
	}
	return false, err
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// sanitizeName produces a single-segment, VFS-safe filename component capped at 120 UTF-8 bytes.
func sanitizeName(name string) string {
	base := path.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		switch {
		case r == 0 || r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('_')
		case unicode.IsControl(r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	s = strings.Trim(s, ".")
	if s == "" {
		return "item"
	}
	s = truncateUTF8Bytes(s, 120)
	if s == "" || s == "." || s == ".." {
		return "item"
	}
	return s
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}
