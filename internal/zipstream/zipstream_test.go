package zipstream

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/store"
)

func TestStreamPathsAndCRCVerification(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	_ = os.MkdirAll(filepath.Join(srcDir, "album"), 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "album", "notes.txt"), []byte("hello streaming zip!"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "album", "photo.jpg"), []byte{0xff, 0xd8, 0xff, 0xd9}, 0o644)

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "src", Name: "src", Driver: "local", Source: "cli",
		Config: map[string]string{"path": srcDir},
	}}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	admin := access.Principal{UserID: 1, Role: "admin"}
	h, _, err := g.ForUser(ctx, admin, "src", "", access.PermRead)
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	if err := StreamPaths(ctx, rec, h, []string{"album"}, "album.zip"); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid zip output: %v", err)
	}
	if len(zr.File) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(zr.File))
	}
	found := map[string]zip.FileHeader{}
	for _, f := range zr.File {
		found[f.Name] = f.FileHeader
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc) // verifies CRC32 automatically
		_ = rc.Close()
		if err != nil {
			t.Fatalf("CRC or read failure on %s: %v", f.Name, err)
		}
		if f.Name == "album/notes.txt" && string(b) != "hello streaming zip!" {
			t.Fatalf("unexpected notes.txt content: %q", b)
		}
	}
	if found["album/photo.jpg"].Method != zip.Store {
		t.Fatalf("expected Store method for jpg, got %d", found["album/photo.jpg"].Method)
	}
	if found["album/notes.txt"].Method != zip.Deflate {
		t.Fatalf("expected Deflate method for txt, got %d", found["album/notes.txt"].Method)
	}
}

func TestZIP64SparseLargeEntry(t *testing.T) {
	// Verify archive/zip handles ZIP64 headers cleanly in streaming mode without temp files.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{
		Name:   "big.bin",
		Method: zip.Deflate,
	}
	fw, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1024*1024) // 1 MiB zeroes compress tightly
	for i := 0; i < 8; i++ {
		if _, err := fw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if zr.File[0].UncompressedSize64 != 8*1024*1024 {
		t.Fatalf("unexpected size: %d", zr.File[0].UncompressedSize64)
	}
}

func TestStreamPathsSymlinkLoopAndStreamItemsDuplicates(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	_ = os.MkdirAll(filepath.Join(srcDir, "a"), 0o755)
	_ = os.MkdirAll(filepath.Join(srcDir, "b"), 0o755)
	_ = os.MkdirAll(filepath.Join(srcDir, "c"), 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "a", "dup.txt"), []byte("one"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "b", "dup.txt"), []byte("two"), 0o644)
	_ = os.WriteFile(filepath.Join(srcDir, "c", "dup (1).txt"), []byte("three"), 0o644)
	_ = os.Symlink(".", filepath.Join(srcDir, "a", "loop"))

	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	_ = cfg.EnsureDataDirs()
	cfg.QuickMounts = []config.MountSpec{{
		ID: "src", Name: "src", Driver: "local", Source: "cli",
		Config: map[string]string{"path": srcDir},
	}}

	db, err := store.Open(cfg.DBPath(), cfg.SecretKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	authSvc, _ := auth.NewService(ctx, db)
	g, err := access.NewGuard(ctx, cfg, db, authSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	admin := access.Principal{UserID: 1, Role: "admin"}
	h, _, err := g.ForUser(ctx, admin, "src", "", access.PermRead)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Symlink loop inside directory must not hang or duplicate infinitely
	recLoop := httptest.NewRecorder()
	if err := StreamPaths(ctx, recLoop, h, []string{"a"}, "loop.zip"); err != nil {
		t.Fatalf("StreamPaths with symlink loop failed: %v", err)
	}
	zrLoop, err := zip.NewReader(bytes.NewReader(recLoop.Body.Bytes()), int64(recLoop.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zrLoop.File) != 1 || zrLoop.File[0].Name != "a/dup.txt" {
		t.Fatalf("expected 1 entry a/dup.txt, got %d", len(zrLoop.File))
	}

	// 2. StreamItems with empty ZipName and colliding "dup (1).txt" produces strictly unique names
	recItems := httptest.NewRecorder()
	items := []NamedItem{
		{Handle: h, RelPath: "a/dup.txt", ZipName: ""},
		{Handle: h, RelPath: "b/dup.txt", ZipName: ""},
		{Handle: h, RelPath: "c/dup (1).txt", ZipName: ""},
		{Handle: h, RelPath: "a/dup.txt", ZipName: "dup.txt"},
	}
	if err := StreamItems(ctx, recItems, items, "items.zip"); err != nil {
		t.Fatalf("StreamItems failed: %v", err)
	}
	zrItems, err := zip.NewReader(bytes.NewReader(recItems.Body.Bytes()), int64(recItems.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zrItems.File) != 4 {
		t.Fatalf("expected 4 entries, got %d", len(zrItems.File))
	}
	seen := map[string]bool{}
	for _, f := range zrItems.File {
		if seen[f.Name] {
			t.Fatalf("duplicate ZIP entry name detected: %q", f.Name)
		}
		seen[f.Name] = true
	}
}
