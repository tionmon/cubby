package versions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	MaxSnapshotSize    = 2 * 1024 * 1024 // 2 MiB
	MaxVersionsPerItem = 20
)

var (
	ErrNotFound = errors.New("versions: not found")
)

// FileVersionMeta holds metadata for a stored text file version (without content body).
type FileVersionMeta struct {
	ID        int64  `json:"id"`
	MountID   string `json:"mount_id"`
	Path      string `json:"path"`
	UserID    int64  `json:"user_id"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	CreatedAt int64  `json:"created_at"`
}

// FileVersion holds a stored text file version including its content.
type FileVersion struct {
	FileVersionMeta
	Content string `json:"content"`
}

// MemoVersion holds a historical snapshot of a memo's content.
type MemoVersion struct {
	ID        int64  `json:"id"`
	MemoID    int64  `json:"memo_id"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"created_at"`
}

// Service manages lightweight UTF-8 file version history and memo version history.
type Service struct {
	db    *store.DB
	guard *access.Guard
}

// New constructs a versions Service backed by db and access.Guard.
func New(db *store.DB, guard *access.Guard) *Service {
	return &Service{db: db, guard: guard}
}

// SnapshotFile records a text snapshot for (mountID, relPath) if content is valid UTF-8,
// contains no NUL bytes, does not exceed MaxSnapshotSize, and differs in SHA-256 from the latest version.
// Keeps at most MaxVersionsPerItem newest versions per (mountID, path).
func (s *Service) SnapshotFile(ctx context.Context, p access.Principal, mountID, relPath string, content []byte) error {
	if len(content) > MaxSnapshotSize {
		return nil
	}
	if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return nil
	}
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

	sum := sha256.Sum256(content)
	shaHex := hex.EncodeToString(sum[:])

	var uid any
	if !p.IsAnonymous && p.UserID > 0 {
		uid = p.UserID
	}
	now := time.Now().Unix()

	return s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var latestSHA string
		err := tx.QueryRowContext(ctx, `
			SELECT sha256 FROM file_versions
			WHERE mount_id = ? AND path = ?
			ORDER BY id DESC
			LIMIT 1
		`, mountID, cleaned).Scan(&latestSHA)
		if err == nil && latestSHA == shaHex {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO file_versions(mount_id, path, user_id, size, sha256, content, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?)
		`, mountID, cleaned, uid, int64(len(content)), shaHex, string(content), now); err != nil {
			return err
		}

		_, err = tx.ExecContext(ctx, `
			DELETE FROM file_versions
			WHERE mount_id = ? AND path = ?
			  AND id NOT IN (
			    SELECT id FROM file_versions
			    WHERE mount_id = ? AND path = ?
			    ORDER BY id DESC
			    LIMIT ?
			  )
		`, mountID, cleaned, mountID, cleaned, MaxVersionsPerItem)
		return err
	})
}

// SnapshotExistingFile reads the current file via Guard (PermRead) and snapshots it if it exists,
// is not a directory, and fits within MaxSnapshotSize. Returns nil if the file does not exist yet.
func (s *Service) SnapshotExistingFile(ctx context.Context, p access.Principal, mountID, relPath string) error {
	h, cleaned, err := s.guard.ForUser(ctx, p, mountID, relPath, access.PermRead)
	if err != nil {
		return err
	}
	if cleaned == "" {
		return nil
	}
	st, err := h.Stat(ctx, cleaned)
	if err != nil {
		if errors.Is(err, vfs.ErrNotFound) {
			return nil
		}
		return err
	}
	if st.IsDir || st.Size > MaxSnapshotSize {
		return nil
	}

	rc, err := h.Open(ctx, cleaned)
	if err != nil {
		if errors.Is(err, vfs.ErrNotFound) {
			return nil
		}
		return err
	}
	data, readErr := io.ReadAll(io.LimitReader(rc, MaxSnapshotSize+1))
	_ = rc.Close()
	if readErr != nil {
		return readErr
	}
	if len(data) > MaxSnapshotSize {
		return nil
	}
	return s.SnapshotFile(ctx, p, mountID, cleaned, data)
}

// ListFileVersions lists version metadata for (mountID, relPath), ordered newest first.
// Verifies PermRead on the target file path.
func (s *Service) ListFileVersions(ctx context.Context, p access.Principal, mountID, relPath string) ([]FileVersionMeta, error) {
	_, cleaned, err := s.guard.ForUser(ctx, p, mountID, relPath, access.PermRead)
	if err != nil {
		return nil, err
	}
	if cleaned == "" {
		return nil, vfs.ErrInvalidPath
	}

	rows, err := s.db.Read.QueryContext(ctx, `
		SELECT id, mount_id, path, user_id, size, sha256, created_at
		FROM file_versions
		WHERE mount_id = ? AND path = ?
		ORDER BY id DESC
	`, mountID, cleaned)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []FileVersionMeta{}
	for rows.Next() {
		var (
			m   FileVersionMeta
			uid sql.NullInt64
		)
		if err := rows.Scan(&m.ID, &m.MountID, &m.Path, &uid, &m.Size, &m.SHA256, &m.CreatedAt); err != nil {
			return nil, err
		}
		if uid.Valid {
			m.UserID = uid.Int64
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetFileVersion fetches a file version by ID after verifying PermRead on its (mount_id, path).
func (s *Service) GetFileVersion(ctx context.Context, p access.Principal, id int64) (*FileVersion, error) {
	fv, err := s.fetchFileVersion(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, _, err := s.guard.ForUser(ctx, p, fv.MountID, fv.Path, access.PermRead); err != nil {
		return nil, err
	}
	return fv, nil
}

// RestoreFileVersion verifies PermWrite on the version's (mount_id, path), snapshots the current file
// so the restore is undoable, writes the version's content back via Handle.Create, and returns the restored version.
func (s *Service) RestoreFileVersion(ctx context.Context, p access.Principal, id int64) (*FileVersion, error) {
	fv, err := s.fetchFileVersion(ctx, id)
	if err != nil {
		return nil, err
	}
	h, cleaned, err := s.guard.ForUser(ctx, p, fv.MountID, fv.Path, access.PermWrite)
	if err != nil {
		return nil, err
	}
	if cleaned == "" {
		return nil, vfs.ErrInvalidPath
	}

	// Snapshot the current file first so restore can be undone.
	if h.Perm().Has(access.PermRead) {
		_ = s.SnapshotExistingFile(ctx, p, fv.MountID, cleaned)
	}

	contentBytes := []byte(fv.Content)
	wc, err := h.Create(ctx, cleaned, int64(len(contentBytes)))
	if err != nil {
		return nil, err
	}
	if _, err := wc.Write(contentBytes); err != nil {
		_ = wc.Close()
		return nil, err
	}
	if err := wc.Close(); err != nil {
		return nil, err
	}
	return fv, nil
}

func (s *Service) fetchFileVersion(ctx context.Context, id int64) (*FileVersion, error) {
	var (
		fv  FileVersion
		uid sql.NullInt64
	)
	err := s.db.Read.QueryRowContext(ctx, `
		SELECT id, mount_id, path, user_id, size, sha256, content, created_at
		FROM file_versions
		WHERE id = ?
	`, id).Scan(&fv.ID, &fv.MountID, &fv.Path, &uid, &fv.Size, &fv.SHA256, &fv.Content, &fv.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if uid.Valid {
		fv.UserID = uid.Int64
	}
	return &fv, nil
}

// SnapshotMemo stores a version snapshot of memoID's content if it differs from the latest snapshot,
// retaining at most MaxVersionsPerItem newest versions per memo.
func (s *Service) SnapshotMemo(ctx context.Context, memoID int64, content string) error {
	if memoID <= 0 {
		return errors.New("versions: invalid memo id")
	}
	now := time.Now().Unix()

	return s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var latestContent string
		err := tx.QueryRowContext(ctx, `
			SELECT content FROM memo_versions
			WHERE memo_id = ?
			ORDER BY id DESC
			LIMIT 1
		`, memoID).Scan(&latestContent)
		if err == nil && latestContent == content {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO memo_versions(memo_id, content, created_at)
			VALUES(?, ?, ?)
		`, memoID, content, now); err != nil {
			return err
		}

		_, err = tx.ExecContext(ctx, `
			DELETE FROM memo_versions
			WHERE memo_id = ?
			  AND id NOT IN (
			    SELECT id FROM memo_versions
			    WHERE memo_id = ?
			    ORDER BY id DESC
			    LIMIT ?
			  )
		`, memoID, memoID, MaxVersionsPerItem)
		return err
	})
}

// ListMemoVersions lists all stored versions of a memo, ordered newest first.
func (s *Service) ListMemoVersions(ctx context.Context, memoID int64) ([]MemoVersion, error) {
	rows, err := s.db.Read.QueryContext(ctx, `
		SELECT id, memo_id, content, created_at
		FROM memo_versions
		WHERE memo_id = ?
		ORDER BY id DESC
	`, memoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []MemoVersion{}
	for rows.Next() {
		var mv MemoVersion
		if err := rows.Scan(&mv.ID, &mv.MemoID, &mv.Content, &mv.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, mv)
	}
	return out, rows.Err()
}

// GetMemoVersion returns a single memo version matching both memoID and versionID.
func (s *Service) GetMemoVersion(ctx context.Context, memoID, versionID int64) (*MemoVersion, error) {
	var mv MemoVersion
	err := s.db.Read.QueryRowContext(ctx, `
		SELECT id, memo_id, content, created_at
		FROM memo_versions
		WHERE id = ? AND memo_id = ?
	`, versionID, memoID).Scan(&mv.ID, &mv.MemoID, &mv.Content, &mv.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &mv, nil
}
