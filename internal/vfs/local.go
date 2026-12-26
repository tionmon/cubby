package vfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

const localSortLimit = 10000

// LocalFS confines all operations to a root directory using Go's kernel-enforced os.Root.
type LocalFS struct {
	root    *os.Root
	rootDir string
}

// NewLocal opens rootDir inside an os.Root jail.
func NewLocal(rootDir string) (*LocalFS, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("local vfs mkdir %s: %w", rootDir, err)
	}
	r, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, fmt.Errorf("open os.Root %s: %w", rootDir, err)
	}
	return &LocalFS{root: r, rootDir: rootDir}, nil
}

func (l *LocalFS) Close() error {
	if l.root != nil {
		return l.root.Close()
	}
	return nil
}

func (l *LocalFS) Caps() Caps {
	return Caps{
		Presign:    false,
		ServerCopy: true,
		Rename:     true,
		Thumbnails: true,
	}
}

func (l *LocalFS) RootDir() string {
	return l.rootDir
}

func mapOSErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if errors.Is(err, os.ErrExist) {
		return ErrExist
	}
	return err
}

func targetName(rel string) string {
	if rel == "" {
		return "."
	}
	return rel
}

func (l *LocalFS) List(ctx context.Context, dir string, cursor string, limit int) ([]Entry, string, error) {
	rel, err := CleanRel(dir)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	offset := 0
	if cursor != "" {
		if n, err := strconv.Atoi(cursor); err == nil && n > 0 {
			offset = n
		}
	}

	f, err := l.root.Open(targetName(rel))
	if err != nil {
		return nil, "", mapOSErr(err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, "", mapOSErr(err)
	}
	if !st.IsDir() {
		return nil, "", ErrNotDir
	}

	entries := make([]Entry, 0, 64)
	largeMode := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		batch, err := f.ReadDir(512)
		for _, de := range batch {
			name := de.Name()
			if name == "." || name == ".." {
				continue
			}
			info, ierr := de.Info()
			if ierr != nil {
				continue
			}
			// Check symlink safety by statting through os.Root if it's a symlink
			isDir := info.IsDir()
			isSymlink := info.Mode()&os.ModeSymlink != 0
			size := info.Size()
			modTime := info.ModTime()
			if isSymlink {
				childRel := name
				if rel != "" {
					childRel = rel + "/" + name
				}
				lst, lerr := l.root.Stat(childRel)
				if lerr != nil {
					// Symlink pointing outside os.Root or broken — hide safely!
					continue
				}
				isDir = lst.IsDir()
				size = lst.Size()
				modTime = lst.ModTime()
			}
			e := Entry{
				Name:      name,
				Path:      joinRel(rel, name),
				Size:      size,
				ModTime:   modTime,
				IsDir:     isDir,
				IsSymlink: isSymlink,
				ETag:      fmt.Sprintf(`"%x-%x"`, modTime.UnixNano(), size),
			}
			if !isDir {
				e.Mime = GuessMime(name)
			}
			entries = append(entries, e)
		}
		if len(entries) > localSortLimit {
			largeMode = true
			if len(entries) >= offset+limit+1 {
				break
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", mapOSErr(err)
		}
	}

	if !largeMode {
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
		})
	}

	if offset >= len(entries) {
		return []Entry{}, "", nil
	}
	end := offset + limit
	next := ""
	if end < len(entries) {
		next = strconv.Itoa(end)
	} else {
		end = len(entries)
	}
	return entries[offset:end], next, nil
}

func (l *LocalFS) Stat(ctx context.Context, p string) (Entry, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return Entry{}, err
	}
	st, err := l.root.Stat(targetName(rel))
	if err != nil {
		return Entry{}, mapOSErr(err)
	}
	name := path.Base(rel)
	if rel == "" {
		name = "/"
	}
	e := Entry{
		Name:    name,
		Path:    rel,
		Size:    st.Size(),
		ModTime: st.ModTime(),
		IsDir:   st.IsDir(),
		ETag:    fmt.Sprintf(`"%x-%x"`, st.ModTime().UnixNano(), st.Size()),
	}
	if !e.IsDir {
		e.Mime = GuessMime(name)
	}
	return e, nil
}

func (l *LocalFS) Open(ctx context.Context, p string) (ReadSeekCloser, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, ErrIsDir
	}
	f, err := l.root.Open(rel)
	if err != nil {
		return nil, mapOSErr(err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, mapOSErr(err)
	}
	if st.IsDir() {
		_ = f.Close()
		return nil, ErrIsDir
	}
	return f, nil
}

func (l *LocalFS) Create(ctx context.Context, p string, size int64) (io.WriteCloser, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, ErrInvalidPath
	}
	parent := path.Dir(rel)
	if parent != "" && parent != "." {
		if err := l.root.MkdirAll(parent, 0o755); err != nil {
			return nil, mapOSErr(err)
		}
	}
	f, err := l.root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, mapOSErr(err)
	}
	return f, nil
}

func (l *LocalFS) Mkdir(ctx context.Context, p string) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	return mapOSErr(l.root.MkdirAll(rel, 0o755))
}

func (l *LocalFS) Remove(ctx context.Context, p string, recursive bool) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return fmt.Errorf("%w: cannot remove root", ErrInvalidPath)
	}
	if recursive {
		return mapOSErr(l.root.RemoveAll(rel))
	}
	return mapOSErr(l.root.Remove(rel))
}

func (l *LocalFS) Rename(ctx context.Context, from, to string) error {
	src, err := CleanRel(from)
	if err != nil {
		return err
	}
	dst, err := CleanRel(to)
	if err != nil {
		return err
	}
	if src == "" || dst == "" {
		return ErrInvalidPath
	}
	parent := path.Dir(dst)
	if parent != "" && parent != "." {
		if err := l.root.MkdirAll(parent, 0o755); err != nil {
			return mapOSErr(err)
		}
	}
	return mapOSErr(l.root.Rename(src, dst))
}

const maxLocalCopyDepth = 64

func (l *LocalFS) Copy(ctx context.Context, from, to string) error {
	src, err := CleanRel(from)
	if err != nil {
		return err
	}
	dst, err := CleanRel(to)
	if err != nil {
		return err
	}
	if src == "" || dst == "" {
		return ErrInvalidPath
	}
	if dst == src || strings.HasPrefix(dst, src+"/") {
		return fmt.Errorf("%w: cannot copy path into itself", ErrInvalidPath)
	}
	return l.copyRecursive(ctx, src, dst, 0)
}

func (l *LocalFS) copyRecursive(ctx context.Context, src, dst string, depth int) error {
	if depth > maxLocalCopyDepth {
		return fmt.Errorf("%w: copy recursion depth exceeded", ErrInvalidPath)
	}
	lst, err := l.root.Lstat(src)
	if err != nil {
		return mapOSErr(err)
	}
	var st os.FileInfo
	if lst.Mode()&os.ModeSymlink != 0 {
		st, err = l.root.Stat(src)
		if err != nil {
			if depth > 0 {
				// Skip broken or out-of-root symlinks encountered during directory copy.
				return nil
			}
			return mapOSErr(err)
		}
		if st.IsDir() {
			if depth > 0 {
				// Skip symlinked directories during recursive copy to prevent symlink cycle loops.
				return nil
			}
			return fmt.Errorf("%w: cannot copy symlinked directory", ErrInvalidPath)
		}
	} else {
		st = lst
	}

	if st.IsDir() {
		if dst == src || strings.HasPrefix(dst, src+"/") {
			return fmt.Errorf("%w: cannot copy directory into itself", ErrInvalidPath)
		}
		if err := l.root.MkdirAll(dst, 0o755); err != nil {
			return mapOSErr(err)
		}
		f, err := l.root.Open(src)
		if err != nil {
			return mapOSErr(err)
		}
		children, err := f.ReadDir(-1)
		_ = f.Close()
		if err != nil {
			return mapOSErr(err)
		}
		for _, ch := range children {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := l.copyRecursive(ctx, joinRel(src, ch.Name()), joinRel(dst, ch.Name()), depth+1); err != nil {
				return err
			}
		}
		return nil
	}

	in, err := l.root.Open(src)
	if err != nil {
		return mapOSErr(err)
	}
	defer in.Close()

	out, err := l.Create(ctx, dst, st.Size())
	if err != nil {
		return err
	}
	if _, err := CopyBuffered(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func joinRel(a, b string) string {
	if a == "" {
		return b
	}
	return a + "/" + b
}
