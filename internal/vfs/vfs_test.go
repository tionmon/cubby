package vfs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanRelSecurityTable(t *testing.T) {
	badPaths := []string{
		"..",
		"../etc/passwd",
		"a/../../b",
		`a\b`,
		`C:\Windows\System32`,
		"C:secret.txt",
		"foo\x00bar",
		"CON",
		"dir/nul.txt",
		"LPT1",
		strings.Repeat("a", 256),
		strings.Repeat("a/", 2050),
		"foo:bar",
	}
	for _, p := range badPaths {
		if got, err := CleanRel(p); err == nil {
			t.Errorf("CleanRel(%q) unexpectedly succeeded with %q", p, got)
		}
	}

	good := map[string]string{
		"":              "",
		"/":             "",
		".":             "",
		"/photos/2026/": "photos/2026",
		"中文/报告.pdf":     "中文/报告.pdf",
		"a//b/./c.txt":  "a/b/c.txt",
	}
	for in, want := range good {
		got, err := CleanRel(in)
		if err != nil || got != want {
			t.Errorf("CleanRel(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
}

func TestLocalFSAndSymlinkEscapeDenied(t *testing.T) {
	rootDir := t.TempDir()
	outsideDir := t.TempDir()
	secretFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Create symlink inside rootDir pointing outside rootDir
	if err := os.Symlink(secretFile, filepath.Join(rootDir, "escape.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	fs, err := NewLocal(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()

	ctx := context.Background()

	// os.Root must deny opening or statting the symlink escaping rootDir
	if _, err := fs.Open(ctx, "escape.txt"); err == nil {
		t.Fatal("expected symlink escape Open to fail")
	}
	if _, err := fs.Stat(ctx, "escape.txt"); err == nil {
		t.Fatal("expected symlink escape Stat to fail")
	}

	// Normal CRUD + Copy + Rename + List
	if err := fs.Mkdir(ctx, "docs/2026"); err != nil {
		t.Fatal(err)
	}
	wc, err := fs.Create(ctx, "docs/2026/hello.txt", 11)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wc.Write([]byte("hello cubby"))
	if err := wc.Close(); err != nil {
		t.Fatal(err)
	}

	if err := fs.Copy(ctx, "docs/2026/hello.txt", "docs/2026/copy.txt"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Rename(ctx, "docs/2026/copy.txt", "docs/renamed.txt"); err != nil {
		t.Fatal(err)
	}

	rc, err := fs.Open(ctx, "docs/renamed.txt")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(data) != "hello cubby" {
		t.Fatalf("unexpected content: %q", data)
	}

	entries, _, err := fs.List(ctx, "", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	// Escaping symlink should be filtered out of listing
	for _, e := range entries {
		if e.Name == "escape.txt" {
			t.Fatal("escaping symlink should not appear in List")
		}
	}
	if len(entries) != 1 || entries[0].Name != "docs" || !entries[0].IsDir {
		t.Fatalf("unexpected root entries: %+v", entries)
	}

	if err := fs.Remove(ctx, "docs", true); err != nil {
		t.Fatal(err)
	}
}

func TestLocalFSCopySymlinkLoopAndSelfCopy(t *testing.T) {
	rootDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(rootDir, "dir", "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(rootDir, "dir", "a.txt"), []byte("alpha"), 0o644)
	_ = os.WriteFile(filepath.Join(rootDir, "dir", "sub", "b.txt"), []byte("beta"), 0o644)
	if err := os.Symlink("..", filepath.Join(rootDir, "dir", "sub", "loop")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink("dir", filepath.Join(rootDir, "symdir")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	lfs, err := NewLocal(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lfs.Close()
	ctx := context.Background()

	// Self-copy and copy-into-descendant must fail without truncating/corrupting data
	if err := lfs.Copy(ctx, "dir", "dir"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for dir->dir copy, got %v", err)
	}
	if err := lfs.Copy(ctx, "dir", "dir/sub/into"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for dir->dir/sub/into copy, got %v", err)
	}
	if err := lfs.Copy(ctx, "dir/a.txt", "dir/a.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for file->file self copy, got %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(rootDir, "dir", "a.txt")); string(b) != "alpha" {
		t.Fatalf("self-copy corrupted source file: %q", b)
	}
	// Top-level symlinked directory copy must be refused
	if err := lfs.Copy(ctx, "symdir", "symdir_copy"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath copying symlinked dir, got %v", err)
	}
	// Directory containing a symlink loop copies regular files cleanly and skips loop!
	if err := lfs.Copy(ctx, "dir", "dir_copy"); err != nil {
		t.Fatalf("copy dir with symlink loop failed: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(rootDir, "dir_copy", "sub", "b.txt")); err != nil || string(b) != "beta" {
		t.Fatalf("expected sub/b.txt copied, got %q %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(rootDir, "dir_copy", "sub", "loop")); !os.IsNotExist(err) {
		t.Fatal("symlinked directory loop must not be copied")
	}
}

func TestS3FSCopyRenameSelfRejected(t *testing.T) {
	s3fs, err := NewS3(S3Config{
		Endpoint:  "http://127.0.0.1:9",
		Bucket:    "test-bucket",
		AccessKey: "ak",
		SecretKey: "sk",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range [][2]string{{"a", "a"}, {"a", "a/b"}, {"dir/x", "dir/x/y"}} {
		if err := s3fs.Copy(ctx, tc[0], tc[1]); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("S3FS.Copy(%q, %q) = %v, want ErrInvalidPath", tc[0], tc[1], err)
		}
		if err := s3fs.Rename(ctx, tc[0], tc[1]); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("S3FS.Rename(%q, %q) = %v, want ErrInvalidPath", tc[0], tc[1], err)
		}
	}
}

func TestWebDAVFSGuardsRangeFallbackAndStreamingCreate(t *testing.T) {
	stored := map[string][]byte{
		"/sample.txt": []byte("0123456789abcdef"),
	}
	var lastPutLen int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			data, ok := stored[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>`+r.URL.Path+`</D:href>
    <D:propstat>
      <D:prop>
        <D:getcontentlength>`+string([]byte{byte('0' + len(data)/10), byte('0' + len(data)%10)})+`</D:getcontentlength>
        <D:resourcetype/>
      </D:prop>
      <D:status>HTTP/1.1 200 OK</D:status>
    </D:propstat>
  </D:response>
</D:multistatus>`)
		case http.MethodGet:
			data, ok := stored[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			// Deliberately ignore Range header and return 200 OK with full payload!
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			stored[r.URL.Path] = b
			lastPutLen = r.ContentLength
			w.WriteHeader(http.StatusCreated)
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	wfs, err := NewWebDAV(WebDAVConfig{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Root operations must be rejected!
	if _, err := wfs.Create(ctx, "", 5); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("WebDAVFS.Create root expected ErrInvalidPath, got %v", err)
	}
	if err := wfs.Remove(ctx, "", true); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("WebDAVFS.Remove root expected ErrInvalidPath, got %v", err)
	}
	if err := wfs.Rename(ctx, "", "a"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("WebDAVFS.Rename root expected ErrInvalidPath, got %v", err)
	}
	if err := wfs.Copy(ctx, "a", ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("WebDAVFS.Copy root expected ErrInvalidPath, got %v", err)
	}

	// Range fallback: upstream returns 200 OK -> must discard r.offset bytes and serve from byte 10!
	rc, err := wfs.Open(ctx, "sample.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Seek(10, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(got) != "abcdef" {
		t.Fatalf("range 200-fallback mismatch: got %q err=%v, want %q", got, err, "abcdef")
	}

	// Streaming Create uses w.httpCli (Timeout == 0) and writes exact body
	if wfs.httpCli.Timeout != 0 {
		t.Fatalf("expected streaming httpCli Timeout=0, got %v", wfs.httpCli.Timeout)
	}
	wc, err := wfs.Create(ctx, "uploaded.txt", 11)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wc.Write([]byte("hello-dav!!"))
	if err := wc.Close(); err != nil {
		t.Fatal(err)
	}
	if string(stored["/uploaded.txt"]) != "hello-dav!!" || lastPutLen != 11 {
		t.Fatalf("unexpected PUT result: body=%q len=%d", stored["/uploaded.txt"], lastPutLen)
	}
	// Zero-byte Create
	wc0, err := wfs.Create(ctx, "empty.txt", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := wc0.Close(); err != nil {
		t.Fatal(err)
	}
	if len(stored["/empty.txt"]) != 0 || lastPutLen != 0 {
		t.Fatalf("unexpected 0-byte PUT result: body=%q len=%d", stored["/empty.txt"], lastPutLen)
	}
}
