package upload

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	TusVersion = "1.0.0"
	lockShards = 64
)

var ErrQuotaExceeded = errors.New("upload: quota exceeded")

// UploadMeta is persisted in data/tmp/uploads/<id>.meta.json alongside <id>.part.
type UploadMeta struct {
	ID         string            `json:"id"`
	Length     int64             `json:"length"`
	Offset     int64             `json:"offset"`
	Target     string            `json:"target"` // "mount" | "dropzone" | "share" | "memo"
	MountID    string            `json:"mount_id,omitempty"`
	Path       string            `json:"path,omitempty"`
	Filename   string            `json:"filename,omitempty"`
	Token      string            `json:"token,omitempty"`      // dropzone/share token
	UnlockSig  string            `json:"unlock_sig,omitempty"` // unlock cookie if needed
	ShareID    string            `json:"share_id,omitempty"`
	Sender     string            `json:"sender,omitempty"`
	Note       string            `json:"note,omitempty"`
	UserID     int64             `json:"user_id,omitempty"`
	Username   string            `json:"username,omitempty"`
	Role       string            `json:"role,omitempty"`
	Scopes     []string          `json:"scopes,omitempty"`
	IsAnon     bool              `json:"is_anon,omitempty"`
	MaxSize    int64             `json:"max_size,omitempty"`
	CreatedAt  int64             `json:"created_at"`
	Extra      map[string]string `json:"extra,omitempty"`
	Completed  bool              `json:"completed"`
	FinalMount string            `json:"final_mount,omitempty"`
	FinalPath  string            `json:"final_path,omitempty"`
}

// CompletionHook is called when a target upload finishes writing to storage.
type CompletionHook func(ctx context.Context, meta *UploadMeta, size int64) (map[string]any, error)

// Service implements tus 1.0 core + creation + termination with constant-memory streaming.
type Service struct {
	dir     string
	guard   *access.Guard
	db      *store.DB
	maxSize int64 // global default max single upload (e.g., 16 GiB)

	locks           [lockShards]sync.Mutex
	ActiveTransfers atomic.Int64
	OnComplete      CompletionHook
}

func New(uploadsDir string, guard *access.Guard, db *store.DB) *Service {
	_ = os.MkdirAll(uploadsDir, 0o755)
	return &Service{
		dir:     uploadsDir,
		guard:   guard,
		db:      db,
		maxSize: 16 * 1024 * 1024 * 1024, // 16 GiB
	}
}

func (s *Service) SetDefaultMaxSize(n int64) {
	if n > 0 {
		s.maxSize = n
	}
}

func (s *Service) lockFor(id string) *sync.Mutex {
	var h uint32 = 2166136261
	for i := 0; i < len(id); i++ {
		h ^= uint32(id[i])
		h *= 16777619
	}
	return &s.locks[h%lockShards]
}

func isValidShareID(id string) bool {
	if id == "" || id == "." || strings.Contains(id, "/") || strings.Contains(id, `\`) || strings.Contains(id, "..") {
		return false
	}
	cleaned, err := vfs.CleanRel(id)
	return err == nil && cleaned == id && !strings.Contains(cleaned, "/")
}

func (s *Service) verifyShareOwner(ctx context.Context, p access.Principal, shareID string) error {
	if p.IsAnonymous {
		return access.ErrUnauthenticated
	}
	if !p.HasScope("shares") {
		return access.ErrForbidden
	}
	if !isValidShareID(shareID) {
		return fmt.Errorf("%w: invalid share_id", vfs.ErrInvalidPath)
	}
	if s.db == nil {
		return access.ErrForbidden
	}
	var ownerID sql.NullInt64
	err := s.db.Read.QueryRowContext(ctx, `SELECT owner_id FROM shares WHERE id = ?`, shareID).Scan(&ownerID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.ErrShareNotFound
		}
		return err
	}
	if p.IsAdmin() || (ownerID.Valid && ownerID.Int64 == p.UserID) {
		return nil
	}
	return access.ErrForbidden
}

func (s *Service) metaPath(id string) string { return filepath.Join(s.dir, id+".meta.json") }
func (s *Service) partPath(id string) string { return filepath.Join(s.dir, id+".part") }

func (s *Service) saveMeta(m *UploadMeta) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := s.metaPath(m.ID) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.metaPath(m.ID))
}

func (s *Service) loadMeta(id string) (*UploadMeta, error) {
	if !isValidID(id) {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		return nil, err
	}
	var m UploadMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func isValidID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func newUploadID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func setTusHeaders(w http.ResponseWriter) {
	w.Header().Set("Tus-Resumable", TusVersion)
	w.Header().Set("Tus-Version", TusVersion)
	w.Header().Set("Tus-Extension", "creation,termination")
}

// ParseMetadata decodes a tus Upload-Metadata header ("key base64val,key2 base64val2").
func ParseMetadata(header string) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(header) == "" {
		return out
	}
	for _, pair := range strings.Split(header, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		k, v, ok := strings.Cut(pair, " ")
		k = strings.TrimSpace(k)
		if !ok {
			out[k] = ""
			continue
		}
		dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
		if err != nil {
			dec, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(v))
		}
		if err == nil {
			out[k] = string(dec)
		}
	}
	return out
}

// HandleOptions answers OPTIONS /api/uploads.
func (s *Service) HandleOptions(w http.ResponseWriter, r *http.Request) {
	setTusHeaders(w)
	w.Header().Set("Tus-Max-Size", strconv.FormatInt(s.maxSize, 10))
	w.WriteHeader(http.StatusNoContent)
}

// HandleCreate handles POST /api/uploads (tus creation).
func (s *Service) HandleCreate(w http.ResponseWriter, r *http.Request, principal access.Principal) {
	setTusHeaders(w)
	lenHdr := strings.TrimSpace(r.Header.Get("Upload-Length"))
	length, err := strconv.ParseInt(lenHdr, 10, 64)
	if err != nil || length < 0 {
		http.Error(w, "invalid Upload-Length", http.StatusBadRequest)
		return
	}

	md := ParseMetadata(r.Header.Get("Upload-Metadata"))
	target := md["target"]
	if target == "" {
		target = "mount"
	}
	filename := strings.TrimSpace(md["filename"])
	if filename != "" {
		filename = path.Base(strings.ReplaceAll(filename, `\`, "/"))
	}

	maxAllowed := s.maxSize
	meta := &UploadMeta{
		ID:        newUploadID(),
		Length:    length,
		Offset:    0,
		Target:    target,
		MountID:   md["mount"],
		Path:      md["path"],
		Filename:  filename,
		Token:     md["token"],
		ShareID:   md["share_id"],
		Sender:    md["sender"],
		Note:      md["note"],
		UserID:    principal.UserID,
		Username:  principal.Username,
		Role:      principal.Role,
		Scopes:    principal.Scopes,
		IsAnon:    principal.IsAnonymous,
		CreatedAt: time.Now().Unix(),
		Extra:     md,
	}

	// Pre-authorize creation through access.Guard!
	switch target {
	case "mount":
		if meta.MountID == "" {
			http.Error(w, "missing mount metadata", http.StatusBadRequest)
			return
		}
		destPath := meta.Path
		if destPath == "" && meta.Filename != "" {
			destPath = meta.Filename
		}
		if destPath == "" {
			http.Error(w, "missing path or filename metadata", http.StatusBadRequest)
			return
		}
		_, cleaned, err := s.guard.ForUser(r.Context(), principal, meta.MountID, destPath, access.PermWrite)
		if err != nil {
			writeAccessErr(w, err)
			return
		}
		meta.Path = cleaned
	case "dropzone":
		if meta.Token == "" || meta.Filename == "" {
			http.Error(w, "missing dropzone token or filename", http.StatusBadRequest)
			return
		}
		unlock := ""
		if c, err := r.Cookie(auth.ShareUnlockCookieName(meta.Token)); err == nil {
			unlock = c.Value
		}
		// Also try share ID cookie by probing Guard
		_, sa, err := s.guard.ForShare(r.Context(), meta.Token, unlock, meta.Filename, access.PermWrite)
		if errors.Is(err, access.ErrShareLocked) && sa != nil {
			if c, cerr := r.Cookie(auth.ShareUnlockCookieName(sa.ShareID)); cerr == nil {
				unlock = c.Value
				_, sa, err = s.guard.ForShare(r.Context(), meta.Token, unlock, meta.Filename, access.PermWrite)
			}
		}
		if err != nil {
			writeAccessErr(w, err)
			return
		}
		meta.ShareID = sa.ShareID
		meta.UnlockSig = unlock
		if sa.MaxFileSize != nil && *sa.MaxFileSize > 0 {
			if *sa.MaxFileSize < maxAllowed {
				maxAllowed = *sa.MaxFileSize
			}
		}
		if sa.MaxTotalSize != nil && *sa.MaxTotalSize > 0 {
			remaining := *sa.MaxTotalSize - sa.TotalUploaded
			if remaining < 0 {
				remaining = 0
			}
			if length > remaining {
				http.Error(w, "dropzone total size quota exceeded", http.StatusRequestEntityTooLarge)
				return
			}
		}
	case "share":
		if principal.IsAnonymous {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if !principal.HasScope("shares") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if meta.Filename == "" {
			http.Error(w, "missing filename", http.StatusBadRequest)
			return
		}
		if _, err := vfs.CleanRel(meta.Filename); err != nil {
			http.Error(w, "invalid filename", http.StatusBadRequest)
			return
		}
		if !isValidShareID(meta.ShareID) {
			http.Error(w, "invalid share_id", http.StatusBadRequest)
			return
		}
		if err := s.verifyShareOwner(r.Context(), principal, meta.ShareID); err != nil {
			writeAccessErr(w, err)
			return
		}
	case "memo":
		if principal.IsAnonymous {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if !principal.HasScope("memos") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if meta.Filename == "" {
			http.Error(w, "missing filename", http.StatusBadRequest)
			return
		}
		if _, err := vfs.CleanRel(meta.Filename); err != nil {
			http.Error(w, "invalid filename", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "unsupported upload target", http.StatusBadRequest)
		return
	}

	if length > maxAllowed {
		http.Error(w, "upload exceeds maximum allowed size", http.StatusRequestEntityTooLarge)
		return
	}
	meta.MaxSize = maxAllowed

	// Create empty part file + meta
	f, err := os.OpenFile(s.partPath(meta.ID), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		http.Error(w, "create upload failed", http.StatusInternalServerError)
		return
	}
	_ = f.Close()

	if err := s.saveMeta(meta); err != nil {
		_ = os.Remove(s.partPath(meta.ID))
		http.Error(w, "save upload metadata failed", http.StatusInternalServerError)
		return
	}

	// Handle zero-byte upload immediately!
	if length == 0 {
		extra, err := s.finalize(r.Context(), meta)
		if err != nil {
			_ = os.Remove(s.partPath(meta.ID))
			_ = os.Remove(s.metaPath(meta.ID))
			writeAccessErr(w, err)
			return
		}
		if extra != nil {
			if b, err := json.Marshal(extra); err == nil {
				w.Header().Set("X-Cubby-Upload-Result", base64.StdEncoding.EncodeToString(b))
			}
		}
	}

	w.Header().Set("Location", "/api/uploads/"+meta.ID)
	w.Header().Set("Upload-Offset", strconv.FormatInt(meta.Offset, 10))
	w.WriteHeader(http.StatusCreated)
}

// HandleHead handles HEAD /api/uploads/{id}.
func (s *Service) HandleHead(w http.ResponseWriter, r *http.Request, id string) {
	setTusHeaders(w)
	m, err := s.loadMeta(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Upload-Offset", strconv.FormatInt(m.Offset, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(m.Length, 10))
	w.WriteHeader(http.StatusOK)
}

// HandlePatch handles PATCH /api/uploads/{id} with constant-memory 256 KiB streaming.
func (s *Service) HandlePatch(w http.ResponseWriter, r *http.Request, id string) {
	setTusHeaders(w)
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/offset+octet-stream") {
		http.Error(w, "Content-Type must be application/offset+octet-stream", http.StatusUnsupportedMediaType)
		return
	}
	offsetHdr := strings.TrimSpace(r.Header.Get("Upload-Offset"))
	reqOffset, err := strconv.ParseInt(offsetHdr, 10, 64)
	if err != nil || reqOffset < 0 {
		http.Error(w, "invalid Upload-Offset", http.StatusBadRequest)
		return
	}

	mu := s.lockFor(id)
	mu.Lock()
	defer mu.Unlock()

	m, err := s.loadMeta(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if m.Completed {
		w.Header().Set("Upload-Offset", strconv.FormatInt(m.Offset, 10))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if reqOffset != m.Offset {
		http.Error(w, fmt.Sprintf("offset mismatch: got %d want %d", reqOffset, m.Offset), http.StatusConflict)
		return
	}

	remaining := m.Length - m.Offset
	s.ActiveTransfers.Add(1)
	defer s.ActiveTransfers.Add(-1)

	f, err := os.OpenFile(s.partPath(id), os.O_WRONLY, 0o600)
	if err != nil {
		http.Error(w, "upload part missing", http.StatusNotFound)
		return
	}
	if _, err := f.Seek(m.Offset, io.SeekStart); err != nil {
		_ = f.Close()
		http.Error(w, "seek failed", http.StatusInternalServerError)
		return
	}

	prevOffset := m.Offset
	// Read at most remaining+1 bytes to detect overflow (> Upload-Length)
	limited := io.LimitReader(r.Body, remaining+1)
	written, copyErr := vfs.CopyBuffered(f, limited)
	closeErr := f.Close()
	if copyErr != nil {
		// Persist partial progress so client can resume cleanly!
		if closeErr == nil && written > 0 && written <= remaining {
			m.Offset += written
			_ = s.saveMeta(m)
		}
		http.Error(w, "stream interrupted", http.StatusInternalServerError)
		return
	}
	if closeErr != nil {
		_ = os.Truncate(s.partPath(id), prevOffset)
		http.Error(w, "write upload part failed", http.StatusInternalServerError)
		return
	}
	if written > remaining {
		// Truncate back to prevOffset and reject 413
		_ = os.Truncate(s.partPath(id), prevOffset)
		http.Error(w, "upload body exceeds Upload-Length", http.StatusRequestEntityTooLarge)
		return
	}

	newOffset := prevOffset + written
	if newOffset < m.Length {
		m.Offset = newOffset
		if err := s.saveMeta(m); err != nil {
			http.Error(w, "save progress failed", http.StatusInternalServerError)
			return
		}
	} else {
		// Only advance/complete after finalize() succeeds so transient failures allow retry.
		extra, err := s.finalize(r.Context(), m)
		if err != nil {
			_ = os.Truncate(s.partPath(id), prevOffset)
			writeAccessErr(w, err)
			return
		}
		m.Offset = newOffset
		if extra != nil {
			if b, err := json.Marshal(extra); err == nil {
				w.Header().Set("X-Cubby-Upload-Result", base64.StdEncoding.EncodeToString(b))
			}
		}
	}

	w.Header().Set("Upload-Offset", strconv.FormatInt(m.Offset, 10))
	w.WriteHeader(http.StatusNoContent)
}

// HandleDelete handles DELETE /api/uploads/{id} (tus termination).
func (s *Service) HandleDelete(w http.ResponseWriter, r *http.Request, id string) {
	setTusHeaders(w)
	mu := s.lockFor(id)
	mu.Lock()
	defer mu.Unlock()
	if _, err := s.loadMeta(id); err != nil {
		http.NotFound(w, r)
		return
	}
	_ = os.Remove(s.partPath(id))
	_ = os.Remove(s.metaPath(id))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) finalize(ctx context.Context, m *UploadMeta) (map[string]any, error) {
	var (
		h       *access.Handle
		destRel string
		err     error
	)

	switch m.Target {
	case "mount":
		p := access.Principal{
			UserID:      m.UserID,
			Username:    m.Username,
			Role:        m.Role,
			Scopes:      m.Scopes,
			IsAnonymous: m.IsAnon,
		}
		h, destRel, err = s.guard.ForUser(ctx, p, m.MountID, m.Path, access.PermWrite)
		if err != nil {
			return nil, err
		}
		m.FinalMount = m.MountID
		m.FinalPath = destRel
	case "dropzone":
		var sa *access.ShareAccess
		h, sa, err = s.guard.ForShare(ctx, m.Token, m.UnlockSig, m.Filename, access.PermWrite)
		if err != nil {
			return nil, err
		}
		if sa.MaxFileSize != nil && *sa.MaxFileSize > 0 && m.Length > *sa.MaxFileSize {
			return nil, ErrQuotaExceeded
		}
		if sa.MaxTotalSize != nil && *sa.MaxTotalSize > 0 && (sa.TotalUploaded >= *sa.MaxTotalSize || m.Length > *sa.MaxTotalSize-sa.TotalUploaded) {
			return nil, ErrQuotaExceeded
		}
		// Avoid overwriting existing dropzone submissions by adding unique suffix
		destRel = uniqueDropName(m.Filename)
		m.FinalMount = sa.MountID
		if sa.RootPath != "" {
			m.FinalPath = sa.RootPath + "/" + destRel
		} else {
			m.FinalPath = destRel
		}
	case "share":
		p := access.Principal{
			UserID:      m.UserID,
			Username:    m.Username,
			Role:        m.Role,
			Scopes:      m.Scopes,
			IsAnonymous: m.IsAnon,
		}
		if err := s.verifyShareOwner(ctx, p, m.ShareID); err != nil {
			return nil, err
		}
		h, err = s.guard.ForManaged(ctx, "shares/"+m.ShareID, access.PermAll)
		if err != nil {
			return nil, err
		}
		destRel = uniqueDropName(m.Filename)
		m.FinalMount = access.ManagedMountID
		m.FinalPath = "shares/" + m.ShareID + "/" + destRel
	case "memo":
		p := access.Principal{
			UserID:      m.UserID,
			Username:    m.Username,
			Role:        m.Role,
			Scopes:      m.Scopes,
			IsAnonymous: m.IsAnon,
		}
		if p.IsAnonymous {
			return nil, access.ErrUnauthenticated
		}
		if !p.HasScope("memos") || p.UserID <= 0 {
			return nil, access.ErrForbidden
		}
		sub := fmt.Sprintf("memos/%d", m.UserID)
		h, err = s.guard.ForManaged(ctx, sub, access.PermAll)
		if err != nil {
			return nil, err
		}
		destRel = uniqueDropName(m.Filename)
		m.FinalMount = access.ManagedMountID
		m.FinalPath = sub + "/" + destRel
	default:
		return nil, errors.New("unknown target")
	}

	// Stream from part file to Handle.Create (constant 256 KiB memory, works across local, S3, WebDAV).
	src, err := os.Open(s.partPath(m.ID))
	if err != nil {
		return nil, err
	}
	dst, err := h.Create(ctx, destRel, m.Length)
	if err != nil {
		_ = src.Close()
		return nil, err
	}
	_, copyErr := vfs.CopyBuffered(dst, src)
	closeErr := dst.Close()
	_ = src.Close()
	if copyErr != nil {
		cleanupDest(ctx, h, destRel)
		return nil, copyErr
	}
	if closeErr != nil {
		cleanupDest(ctx, h, destRel)
		return nil, closeErr
	}

	var result map[string]any
	if s.OnComplete != nil {
		result, err = s.OnComplete(ctx, m, m.Length)
		if err != nil {
			cleanupDest(ctx, h, destRel)
			return nil, err
		}
	}

	m.Offset = m.Length
	m.Completed = true
	_ = os.Remove(s.partPath(m.ID))
	_ = os.Remove(s.metaPath(m.ID))
	return result, nil
}

func cleanupDest(ctx context.Context, h *access.Handle, destRel string) {
	if err := h.Remove(ctx, destRel, false); err != nil {
		_ = h.RollbackCreate(ctx, destRel)
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	for len(s) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		if size <= 0 {
			s = s[:maxBytes]
			break
		}
		s = s[:len(s)-size]
	}
	return s
}

func uniqueDropName(filename string) string {
	base := path.Base(strings.ReplaceAll(filename, `\`, "/"))
	if base == "" || base == "." || base == "/" {
		base = "file"
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	const suffixLen = 7 // "_" + 6 hex chars
	const maxBaseBytes = 255 - suffixLen
	if len(ext) > maxBaseBytes {
		ext = ""
		stem = base
	}
	maxStemBytes := maxBaseBytes - len(ext)
	if len(stem) > maxStemBytes {
		stem = truncateUTF8(stem, maxStemBytes)
	}
	if stem == "" && ext == "" {
		stem = "file"
	}
	suffix := make([]byte, 3)
	_, _ = rand.Read(suffix)
	return fmt.Sprintf("%s_%s%s", stem, hex.EncodeToString(suffix), ext)
}

// CleanStale removes unfinished tus uploads older than maxAge.
func (s *Service) CleanStale(maxAge time.Duration) int {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".meta.json") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".meta.json")
		_ = os.Remove(s.metaPath(id))
		_ = os.Remove(s.partPath(id))
		removed++
	}
	return removed
}

func writeAccessErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, access.ErrUnauthenticated):
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
	case errors.Is(err, access.ErrForbidden), errors.Is(err, access.ErrReadOnly):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, access.ErrMountNotFound), errors.Is(err, access.ErrShareNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, access.ErrShareExpired):
		http.Error(w, err.Error(), http.StatusGone)
	case errors.Is(err, access.ErrShareLocked):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, ErrQuotaExceeded):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
	case errors.Is(err, vfs.ErrInvalidPath):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
