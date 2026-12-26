package vfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound    = errors.New("vfs: not found")
	ErrInvalidPath = errors.New("vfs: invalid path")
	ErrNotDir      = errors.New("vfs: not a directory")
	ErrIsDir       = errors.New("vfs: is a directory")
	ErrExist       = errors.New("vfs: already exists")
	ErrUnsupported = errors.New("vfs: unsupported operation")
)

// Entry represents a file or directory metadata record.
type Entry struct {
	Name      string    `json:"name"`
	Path      string    `json:"path,omitempty"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"mod_time"`
	IsDir     bool      `json:"is_dir"`
	IsSymlink bool      `json:"is_symlink,omitempty"`
	Mime      string    `json:"mime,omitempty"`
	ETag      string    `json:"etag,omitempty"`
}

// Caps advertises optional capabilities of a VFS backend.
type Caps struct {
	Presign    bool `json:"presign"`
	ServerCopy bool `json:"server_copy"`
	Rename     bool `json:"rename"`
	Thumbnails bool `json:"thumbnails"`
}

// ReadSeekCloser is returned by FS.Open for streaming + HTTP Range downloads.
type ReadSeekCloser interface {
	io.Reader
	io.Seeker
	io.Closer
}

// MultipartPlan describes a presigned multipart upload plan for S3 direct uploads.
type MultipartPlan struct {
	UploadID string          `json:"upload_id"`
	Key      string          `json:"key"`
	PartSize int64           `json:"part_size"`
	Parts    []PresignedPart `json:"parts"`
}

type PresignedPart struct {
	PartNumber int    `json:"part_number"`
	URL        string `json:"url"`
}

type CompletedPart struct {
	PartNumber int    `json:"part_number"`
	ETag       string `json:"etag"`
}

// FS is the storage backend interface.
// Handlers MUST NOT construct or hold FS directly — always go through access.Guard.
type FS interface {
	List(ctx context.Context, dir string, cursor string, limit int) (entries []Entry, next string, err error)
	Stat(ctx context.Context, p string) (Entry, error)
	Open(ctx context.Context, p string) (ReadSeekCloser, error)
	Create(ctx context.Context, p string, size int64) (io.WriteCloser, error)
	Mkdir(ctx context.Context, p string) error
	Remove(ctx context.Context, p string, recursive bool) error
	Rename(ctx context.Context, from, to string) error
	Copy(ctx context.Context, from, to string) error
	Caps() Caps
	Close() error
}

// Presigner is optionally implemented by S3 mounts with direct=true.
type Presigner interface {
	PresignGet(ctx context.Context, p string, ttl time.Duration, filename string) (string, error)
	PresignMultipart(ctx context.Context, p string, size int64) (*MultipartPlan, error)
	CompleteMultipart(ctx context.Context, p, uploadID string, parts []CompletedPart) error
	AbortMultipart(ctx context.Context, p, uploadID string) error
}

// CORSChecker is optionally implemented by S3 mounts to verify bucket CORS settings.
type CORSChecker interface {
	CheckCORS(ctx context.Context) (ok bool, detail string)
}

// BufPool provides pooled 256 KiB buffers for constant-memory streaming I/O.
var BufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 256*1024)
		return &b
	},
}

// CopyBuffered copies src to dst using a pooled 256 KiB buffer.
func CopyBuffered(dst io.Writer, src io.Reader) (int64, error) {
	bp := BufPool.Get().(*[]byte)
	defer BufPool.Put(bp)
	return io.CopyBuffer(dst, src, *bp)
}

var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// CleanRel validates and normalizes a relative VFS path (without leading slash).
// Rejects NUL bytes, backslashes, "..", Windows drive prefixes, reserved device names,
// segments > 255 bytes, and total paths > 4096 bytes.
func CleanRel(p string) (string, error) {
	if len(p) > 4096 {
		return "", fmt.Errorf("%w: path too long", ErrInvalidPath)
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%w: NUL byte", ErrInvalidPath)
	}
	if strings.ContainsRune(p, '\\') {
		return "", fmt.Errorf("%w: backslash forbidden", ErrInvalidPath)
	}
	trimmed := strings.TrimSpace(p)
	if len(trimmed) >= 2 && trimmed[1] == ':' && ((trimmed[0] >= 'A' && trimmed[0] <= 'Z') || (trimmed[0] >= 'a' && trimmed[0] <= 'z')) {
		return "", fmt.Errorf("%w: drive letter forbidden", ErrInvalidPath)
	}

	// Reject any literal ".." segment before cleaning so traversal attempts fail loudly.
	raw := strings.Trim(p, "/")
	if raw == "" || raw == "." {
		return "", nil
	}
	parts := strings.Split(raw, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", fmt.Errorf("%w: parent traversal", ErrInvalidPath)
		}
		if len(seg) > 255 {
			return "", fmt.Errorf("%w: segment too long", ErrInvalidPath)
		}
		if strings.ContainsRune(seg, ':') {
			return "", fmt.Errorf("%w: colon in segment", ErrInvalidPath)
		}
		upper := strings.ToUpper(seg)
		base := upper
		if dot := strings.IndexByte(upper, '.'); dot >= 0 {
			base = upper[:dot]
		}
		if windowsReserved[base] {
			return "", fmt.Errorf("%w: reserved name %q", ErrInvalidPath, seg)
		}
		cleanParts = append(cleanParts, seg)
	}
	if len(cleanParts) == 0 {
		return "", nil
	}
	res := path.Join(cleanParts...)
	if res == "." || res == "/" {
		return "", nil
	}
	return res, nil
}

// GuessMime returns a MIME type from file extension.
func GuessMime(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return "application/octet-stream"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		if semi := strings.IndexByte(ct, ';'); semi >= 0 {
			ct = strings.TrimSpace(ct[:semi])
		}
		return ct
	}
	switch ext {
	case ".md", ".markdown":
		return "text/markdown"
	case ".ts", ".tsx", ".mts":
		return "text/typescript"
	case ".go", ".rs", ".py", ".sh", ".toml", ".yaml", ".yml", ".sql":
		return "text/plain"
	case ".webp":
		return "image/webp"
	case ".avif":
		return "image/avif"
	case ".mkv":
		return "video/x-matroska"
	case ".flac":
		return "audio/flac"
	case ".opus":
		return "audio/opus"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	default:
		return "application/octet-stream"
	}
}
