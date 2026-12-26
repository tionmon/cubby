package zipstream

import (
	"archive/zip"
	"context"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	maxWalkDepth   = 32
	maxWalkEntries = 100_000
)

// Already-compressed extensions are stored without re-compression to save CPU and RAM.
var storeOnlyExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".avif": true,
	".mp4": true, ".mkv": true, ".webm": true, ".mov": true, ".avi": true,
	".mp3": true, ".aac": true, ".m4a": true, ".ogg": true, ".opus": true, ".flac": true,
	".zip": true, ".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".7z": true, ".rar": true, ".zst": true, ".br": true,
	".pdf": true, ".docx": true, ".xlsx": true, ".pptx": true, ".woff2": true,
}

func compressionMethod(name string) uint16 {
	if storeOnlyExt[strings.ToLower(filepath.Ext(name))] {
		return zip.Store
	}
	return zip.Deflate
}

// StreamPaths writes selected paths (files or directories) from Handle h directly into HTTP ResponseWriter as a ZIP stream.
func StreamPaths(ctx context.Context, w http.ResponseWriter, h *access.Handle, paths []string, downloadName string) error {
	if downloadName == "" {
		downloadName = "cubby-archive.zip"
	}
	if !strings.HasSuffix(strings.ToLower(downloadName), ".zip") {
		downloadName += ".zip"
	}
	safeName := strings.ReplaceAll(path.Base(downloadName), `"`, `_`)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	zw := zip.NewWriter(w)
	defer zw.Close()

	entryCount := 0
	for _, raw := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		clean, err := vfs.CleanRel(raw)
		if err != nil {
			continue
		}
		st, err := h.Stat(ctx, clean)
		if err != nil {
			continue
		}
		if st.IsDir {
			basePrefix := path.Base(clean)
			if clean == "" {
				basePrefix = ""
			}
			if err := walkDir(ctx, zw, h, clean, basePrefix, 0, &entryCount); err != nil {
				return err
			}
		} else {
			if entryCount >= maxWalkEntries {
				return fmt.Errorf("zipstream: exceeded maximum entry limit (%d)", maxWalkEntries)
			}
			entryCount++
			if err := writeEntry(ctx, zw, h, clean, path.Base(clean), st); err != nil {
				return err
			}
		}
	}
	return zw.Close()
}

// NamedItem represents a single file from an authorized Handle for multi-item share ZIP streaming.
type NamedItem struct {
	Handle  *access.Handle
	RelPath string
	ZipName string
}

func StreamItems(ctx context.Context, w http.ResponseWriter, items []NamedItem, downloadName string) error {
	if downloadName == "" {
		downloadName = "cubby-share.zip"
	}
	if !strings.HasSuffix(strings.ToLower(downloadName), ".zip") {
		downloadName += ".zip"
	}
	safeName := strings.ReplaceAll(path.Base(downloadName), `"`, `_`)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	zw := zip.NewWriter(w)
	defer zw.Close()

	used := map[string]bool{}
	for _, it := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := it.Handle.Stat(ctx, it.RelPath)
		if err != nil || st.IsDir {
			continue
		}
		baseName := strings.TrimPrefix(it.ZipName, "/")
		if baseName == "" {
			baseName = st.Name
		}
		if baseName == "" {
			baseName = "file"
		}
		name := baseName
		if used[name] {
			ext := filepath.Ext(baseName)
			stem := strings.TrimSuffix(baseName, ext)
			for n := 1; ; n++ {
				cand := fmt.Sprintf("%s (%d)%s", stem, n, ext)
				if !used[cand] {
					name = cand
					break
				}
			}
		}
		used[name] = true
		if err := writeEntry(ctx, zw, it.Handle, it.RelPath, name, st); err != nil {
			return err
		}
	}
	return zw.Close()
}

func walkDir(ctx context.Context, zw *zip.Writer, h *access.Handle, dir, zipPrefix string, depth int, entryCount *int) error {
	if depth >= maxWalkDepth {
		return nil
	}
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, next, err := h.List(ctx, dir, cursor, 500)
		if err != nil {
			return err
		}
		for _, e := range entries {
			zipName := e.Name
			if zipPrefix != "" {
				zipName = zipPrefix + "/" + e.Name
			}
			if e.IsDir {
				if e.IsSymlink {
					// Skip symlinked directories to prevent symlink cycle loops.
					continue
				}
				if err := walkDir(ctx, zw, h, e.Path, zipName, depth+1, entryCount); err != nil {
					return err
				}
			} else {
				if *entryCount >= maxWalkEntries {
					return fmt.Errorf("zipstream: exceeded maximum entry limit (%d)", maxWalkEntries)
				}
				*entryCount++
				if err := writeEntry(ctx, zw, h, e.Path, zipName, e); err != nil {
					return err
				}
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return nil
}

func writeEntry(ctx context.Context, zw *zip.Writer, h *access.Handle, relPath, zipName string, st vfs.Entry) error {
	rc, err := h.Open(ctx, relPath)
	if err != nil {
		return err
	}
	defer rc.Close()

	mod := st.ModTime
	if mod.IsZero() {
		mod = time.Now()
	}
	hdr := &zip.FileHeader{
		Name:     strings.TrimPrefix(zipName, "/"),
		Method:   compressionMethod(zipName),
		Modified: mod,
	}
	hdr.SetMode(0o644)
	fw, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = vfs.CopyBuffered(fw, rc)
	return err
}
