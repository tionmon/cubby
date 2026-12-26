package fileindex

import (
	"context"
	"database/sql"
	"log/slog"
	"path"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	maxWalkDepth       = 16
	maxTotalEntries    = 200000
	upsertBatchSize    = 200
	maxSearchCandidate = 150
)

// internalAdmin is used solely for background local-mount filesystem traversal via access.Guard.
// Every search result is independently re-verified for the calling user via guard.ForUser.
var internalAdmin = access.Principal{
	UserID:   1,
	Username: "_fileindex",
	Role:     "admin",
}

// IndexHit represents a file or directory matched by full-text/LIKE index search.
type IndexHit struct {
	MountID string `json:"mount_id"`
	Path    string `json:"path"`
	Name    string `json:"name"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	Mime    string `json:"mime"`
	ModTime int64  `json:"mod_time"`
}

// Stats reports summary metadata for the file index.
type Stats struct {
	TotalEntries int   `json:"total_entries"`
	LastIndexed  int64 `json:"last_indexed"`
	Indexing     bool  `json:"indexing"`
}

// Service maintains and queries the SQLite FTS5 file metadata index across local mounts.
type Service struct {
	db          *store.DB
	guard       *access.Guard
	indexing    atomic.Bool
	lastIndexed atomic.Int64
}

// New constructs a fileindex Service backed by db and access.Guard.
func New(db *store.DB, guard *access.Guard) *Service {
	return &Service{
		db:    db,
		guard: guard,
	}
}

// Stats returns current entry count, last indexed Unix timestamp, and active indexing state.
func (s *Service) Stats(ctx context.Context) (Stats, error) {
	var (
		total   int
		maxTime int64
	)
	if err := s.db.Read.QueryRowContext(ctx,
		"SELECT COUNT(*), COALESCE(MAX(indexed_at), 0) FROM file_index",
	).Scan(&total, &maxTime); err != nil {
		return Stats{}, err
	}
	if mem := s.lastIndexed.Load(); mem > maxTime {
		maxTime = mem
	}
	return Stats{
		TotalEntries: total,
		LastIndexed:  maxTime,
		Indexing:     s.indexing.Load(),
	}, nil
}

// ReindexMount walks and updates the metadata index for a single local mount.
// If another reindex is already in progress, it returns (0, nil) without overlapping.
func (s *Service) ReindexMount(ctx context.Context, mountID string) (int, error) {
	if !s.indexing.CompareAndSwap(false, true) {
		return 0, nil
	}
	defer s.indexing.Store(false)

	found := false
	isLocal := false
	for _, m := range s.guard.ListAllMountsAdmin() {
		id, _ := m["id"].(string)
		if id == mountID {
			found = true
			drv, _ := m["driver"].(string)
			isLocal = drv == "local"
			break
		}
	}
	if !found {
		return 0, access.ErrMountNotFound
	}
	if !isLocal {
		return 0, nil
	}

	remaining := maxTotalEntries
	n, err := s.reindexMountLocked(ctx, mountID, &remaining)
	if err == nil {
		s.lastIndexed.Store(time.Now().Unix())
	}
	return n, err
}

// ReindexAll walks and updates the metadata index across all registered local mounts.
// If another reindex is already in progress, it returns (0, nil) without overlapping.
func (s *Service) ReindexAll(ctx context.Context) (int, error) {
	if !s.indexing.CompareAndSwap(false, true) {
		return 0, nil
	}
	defer s.indexing.Store(false)

	mounts := s.guard.ListAllMountsAdmin()
	remaining := maxTotalEntries
	total := 0
	var firstErr error

	for _, m := range mounts {
		if err := ctx.Err(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		drv, _ := m["driver"].(string)
		if drv != "local" {
			continue
		}
		id, _ := m["id"].(string)
		if id == "" {
			continue
		}
		if remaining <= 0 {
			break
		}
		n, err := s.reindexMountLocked(ctx, id, &remaining)
		total += n
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if ctx.Err() == nil {
		s.lastIndexed.Store(time.Now().Unix())
	}
	return total, firstErr
}

type indexRow struct {
	mountID string
	relPath string
	name    string
	isDir   bool
	size    int64
	mime    string
	modTime int64
}

func (s *Service) reindexMountLocked(ctx context.Context, mountID string, remaining *int) (int, error) {
	h, _, err := s.guard.ForUser(ctx, internalAdmin, mountID, "", access.PermRead)
	if err != nil {
		return 0, err
	}

	scanStart := time.Now().Unix()

	// Ensure same-second rescans can reliably detect and prune deleted rows.
	var prevMax int64
	if err := s.db.Read.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(indexed_at), 0) FROM file_index WHERE mount_id = ?",
		mountID,
	).Scan(&prevMax); err == nil && prevMax >= scanStart {
		_, _ = s.db.WriteExec(ctx,
			"UPDATE file_index SET indexed_at = ? WHERE mount_id = ? AND indexed_at >= ?",
			scanStart-1, mountID, scanStart,
		)
	}

	type dirTask struct {
		rel   string
		depth int
	}

	queue := []dirTask{{rel: "", depth: 0}}
	batch := make([]indexRow, 0, upsertBatchSize)
	indexed := 0
	hitLimit := false

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := s.flushBatch(ctx, batch, scanStart); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}

	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			_ = flush()
			return indexed, err
		}
		task := queue[0]
		queue = queue[1:]

		cursor := ""
		for {
			if err := ctx.Err(); err != nil {
				_ = flush()
				return indexed, err
			}
			entries, next, err := h.List(ctx, task.rel, cursor, 500)
			if err != nil {
				// Skip unreadable/vanished subdirectories without aborting the entire mount scan.
				break
			}
			for _, e := range entries {
				if e.IsSymlink && e.IsDir {
					continue
				}
				if *remaining <= 0 {
					hitLimit = true
					break
				}
				cleaned, cerr := vfs.CleanRel(e.Path)
				if cerr != nil || cleaned == "" {
					continue
				}
				mime := e.Mime
				if !e.IsDir && mime == "" {
					mime = vfs.GuessMime(e.Name)
				}
				batch = append(batch, indexRow{
					mountID: mountID,
					relPath: cleaned,
					name:    e.Name,
					isDir:   e.IsDir,
					size:    e.Size,
					mime:    mime,
					modTime: e.ModTime.Unix(),
				})
				indexed++
				*remaining--

				if len(batch) >= upsertBatchSize {
					if err := flush(); err != nil {
						return indexed, err
					}
				}
				if e.IsDir && task.depth < maxWalkDepth {
					queue = append(queue, dirTask{rel: cleaned, depth: task.depth + 1})
				}
			}
			if hitLimit || next == "" {
				break
			}
			cursor = next
		}
		if hitLimit {
			break
		}
	}

	if err := flush(); err != nil {
		return indexed, err
	}

	// Only prune stale rows if the mount scan completed without cancellation or budget truncation.
	if ctx.Err() == nil && !hitLimit {
		if _, err := s.db.WriteExec(ctx,
			"DELETE FROM file_index WHERE mount_id = ? AND indexed_at < ?",
			mountID, scanStart,
		); err != nil {
			return indexed, err
		}
	}

	return indexed, nil
}

func (s *Service) flushBatch(ctx context.Context, rows []indexRow, indexedAt int64) error {
	return s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO file_index(mount_id, path, name, is_dir, size, mime, mod_time, indexed_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(mount_id, path) DO UPDATE SET
				name = excluded.name,
				is_dir = excluded.is_dir,
				size = excluded.size,
				mime = excluded.mime,
				mod_time = excluded.mod_time,
				indexed_at = excluded.indexed_at
		`)
		if err != nil {
			return err
		}
		defer stmt.Close()

		for _, r := range rows {
			isDirInt := 0
			if r.isDir {
				isDirInt = 1
			}
			if _, err := stmt.ExecContext(ctx,
				r.mountID, r.relPath, r.name, isDirInt, r.size, r.mime, r.modTime, indexedAt,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpsertPath inserts or updates a single path entry in the file index.
func (s *Service) UpsertPath(ctx context.Context, mountID, relPath, name string, isDir bool, size int64, mime string, modTime int64) error {
	if mountID == "" {
		return vfs.ErrInvalidPath
	}
	cleaned, err := vfs.CleanRel(relPath)
	if err != nil {
		return err
	}
	if cleaned == "" {
		return vfs.ErrInvalidPath
	}
	if name == "" {
		name = path.Base(cleaned)
	}
	isDirInt := 0
	if isDir {
		isDirInt = 1
		mime = ""
	} else if mime == "" {
		mime = vfs.GuessMime(name)
	}
	now := time.Now().Unix()

	_, err = s.db.WriteExec(ctx, `
		INSERT INTO file_index(mount_id, path, name, is_dir, size, mime, mod_time, indexed_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(mount_id, path) DO UPDATE SET
			name = excluded.name,
			is_dir = excluded.is_dir,
			size = excluded.size,
			mime = excluded.mime,
			mod_time = excluded.mod_time,
			indexed_at = excluded.indexed_at
	`, mountID, cleaned, name, isDirInt, size, mime, modTime, now)
	return err
}

// DeletePath removes relPath and all of its descendants (relPath/%) from the file index.
func (s *Service) DeletePath(ctx context.Context, mountID, relPath string) error {
	if mountID == "" {
		return vfs.ErrInvalidPath
	}
	cleaned, err := vfs.CleanRel(relPath)
	if err != nil {
		return err
	}
	if cleaned == "" {
		return vfs.ErrInvalidPath
	}
	escaped := escapeLike(cleaned)
	_, err = s.db.WriteExec(ctx, `
		DELETE FROM file_index
		WHERE mount_id = ? AND (path = ? OR path LIKE ? ESCAPE '\')
	`, mountID, cleaned, escaped+"/%")
	return err
}

// Search queries the file index using FTS5 trigram for tokens >= 3 runes and escaped LIKE
// for shorter tokens. Every candidate is strictly authorized via guard.ForUser(..., PermRead).
func (s *Service) Search(ctx context.Context, p access.Principal, mountID, query string, limit int) ([]IndexHit, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > maxSearchCandidate {
		limit = maxSearchCandidate
	}
	candLimit := limit * 3
	if candLimit > maxSearchCandidate {
		candLimit = maxSearchCandidate
	}

	q := strings.TrimSpace(strings.ReplaceAll(query, "\x00", ""))
	if q == "" {
		return []IndexHit{}, nil
	}
	tokens := strings.Fields(q)
	if len(tokens) == 0 {
		return []IndexHit{}, nil
	}

	var ftsTerms []string
	var likeTerms []string
	for _, tok := range tokens {
		if utf8.RuneCountInString(tok) >= 3 {
			ftsTerms = append(ftsTerms, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"`)
		} else {
			likeTerms = append(likeTerms, tok)
		}
	}

	var sb strings.Builder
	var where []string
	var args []any

	sb.WriteString("SELECT fi.mount_id, fi.path, fi.name, fi.is_dir, fi.size, fi.mime, fi.mod_time FROM file_index fi")
	if len(ftsTerms) > 0 {
		sb.WriteString(" JOIN file_index_fts ON file_index_fts.rowid = fi.id")
		where = append(where, "file_index_fts MATCH ?")
		args = append(args, strings.Join(ftsTerms, " AND "))
	}
	if mountID != "" {
		where = append(where, "fi.mount_id = ?")
		args = append(args, mountID)
	}
	for _, lt := range likeTerms {
		pat := "%" + escapeLike(lt) + "%"
		where = append(where, `(fi.name LIKE ? ESCAPE '\' OR fi.path LIKE ? ESCAPE '\')`)
		args = append(args, pat, pat)
	}

	if len(where) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(where, " AND "))
	}
	if len(ftsTerms) > 0 {
		sb.WriteString(" ORDER BY bm25(file_index_fts), fi.is_dir DESC, fi.mod_time DESC LIMIT ?")
	} else {
		sb.WriteString(" ORDER BY fi.is_dir DESC, fi.mod_time DESC, fi.id DESC LIMIT ?")
	}
	args = append(args, candLimit)

	rows, err := s.db.Read.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, err
	}
	candidates := make([]IndexHit, 0, min(candLimit, 64))
	for rows.Next() {
		var (
			hit   IndexHit
			isDir int
		)
		if err := rows.Scan(&hit.MountID, &hit.Path, &hit.Name, &isDir, &hit.Size, &hit.Mime, &hit.ModTime); err != nil {
			_ = rows.Close()
			return nil, err
		}
		hit.IsDir = isDir != 0
		candidates = append(candidates, hit)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Strictly enforce Guard ACL on every single candidate before returning.
	hits := make([]IndexHit, 0, min(len(candidates), limit))
	for _, c := range candidates {
		if len(hits) >= limit {
			break
		}
		if _, _, err := s.guard.ForUser(ctx, p, c.MountID, c.Path, access.PermRead); err != nil {
			continue
		}
		hits = append(hits, c)
	}
	return hits, nil
}

// StartBackground runs an initial ReindexAll 2 seconds after start, then repeats every 15 minutes
// until ctx is canceled.
func (s *Service) StartBackground(ctx context.Context) {
	go func() {
		initial := time.NewTimer(2 * time.Second)
		defer initial.Stop()

		select {
		case <-ctx.Done():
			return
		case <-initial.C:
			if n, err := s.ReindexAll(ctx); err != nil {
				if ctx.Err() == nil {
					slog.Warn("fileindex initial reindex failed", "err", err)
				}
			} else {
				slog.Info("fileindex initial reindex complete", "entries", n)
			}
		}

		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if n, err := s.ReindexAll(ctx); err != nil {
					if ctx.Err() == nil {
						slog.Warn("fileindex periodic reindex failed", "err", err)
					}
				} else {
					slog.Info("fileindex periodic reindex complete", "entries", n)
				}
			}
		}
	}()
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLike(s string) string {
	return likeEscaper.Replace(s)
}
