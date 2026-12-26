package davserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/net/webdav"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/vfs"
	"github.com/fipot/cubby/internal/zipstream"
)

// Server exposes /dav/{mount}/... via x/net/webdav backed strictly by access.Guard,
// plus dufs-style curl extensions (?zip, ?q=, ?json).
type Server struct {
	guard   *access.Guard
	authSvc *auth.Service
	locks   webdav.LockSystem
}

func New(guard *access.Guard, authSvc *auth.Service) *Server {
	return &Server{
		guard:   guard,
		authSvc: authSvc,
		locks:   webdav.NewMemLS(),
	}
}

func (s *Server) authenticate(r *http.Request) (access.Principal, error) {
	ip := auth.ClientIP(r)
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if authHdr != "" {
		// When an Authorization header is supplied, never fall back to a session cookie.
		// 1. Basic auth (username:password or username:cby_token)
		if user, pass, ok := r.BasicAuth(); ok {
			if strings.HasPrefix(pass, "cby_") {
				if u, scopes, err := s.authSvc.ValidateAPIToken(r.Context(), pass); err == nil && u != nil {
					return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, Scopes: scopes, IP: ip}, nil
				}
			}
			if strings.HasPrefix(user, "cby_") {
				if u, scopes, err := s.authSvc.ValidateAPIToken(r.Context(), user); err == nil && u != nil {
					return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, Scopes: scopes, IP: ip}, nil
				}
			}
			u, err := s.authSvc.AuthenticateBasic(r.Context(), user, pass, ip)
			if err == nil && u != nil {
				return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, IP: ip}, nil
			}
			if errors.Is(err, auth.ErrRateLimited) || errors.Is(err, auth.ErrBanned) {
				return access.Principal{IP: ip, IsAnonymous: true}, err
			}
			return access.Principal{IP: ip, IsAnonymous: true}, access.ErrUnauthenticated
		}
		// 2. Bearer API token
		if len(authHdr) > 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
			tok := strings.TrimSpace(authHdr[7:])
			if u, scopes, err := s.authSvc.ValidateAPIToken(r.Context(), tok); err == nil && u != nil {
				return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, Scopes: scopes, IP: ip}, nil
			}
			return access.Principal{IP: ip, IsAnonymous: true}, access.ErrUnauthenticated
		}
		return access.Principal{IP: ip, IsAnonymous: true}, access.ErrUnauthenticated
	}
	// 3. Session cookie (only when no Authorization header was sent)
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if u, err := s.authSvc.ValidateSession(r.Context(), c.Value); err == nil && u != nil {
			return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, IP: ip}, nil
		}
	}
	return access.Principal{IP: ip, IsAnonymous: true}, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/dav/")
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" {
		http.NotFound(w, r)
		return
	}
	mountID, relPath, _ := strings.Cut(trimmed, "/")
	if mountID == "" {
		http.NotFound(w, r)
		return
	}

	principal, authErr := s.authenticate(r)
	if authErr != nil {
		s.writeErr(w, r, authErr)
		return
	}

	// dufs-style curl extensions on GET
	if r.Method == http.MethodGet {
		q := r.URL.Query()
		if q.Has("zip") {
			h, cleaned, err := s.guard.ForUser(r.Context(), principal, mountID, relPath, access.PermRead)
			if err != nil {
				s.writeErr(w, r, err)
				return
			}
			dlName := mountID + ".zip"
			if cleaned != "" {
				dlName = path.Base(cleaned) + ".zip"
			}
			_ = zipstream.StreamPaths(r.Context(), w, h, []string{cleaned}, dlName)
			return
		}
		if q.Has("json") {
			h, cleaned, err := s.guard.ForUser(r.Context(), principal, mountID, relPath, access.PermRead)
			if err != nil {
				s.writeErr(w, r, err)
				return
			}
			entries, next, err := h.List(r.Context(), cleaned, q.Get("cursor"), 500)
			if err != nil {
				s.writeErr(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries, "next": next})
			return
		}
		if kw := strings.TrimSpace(q.Get("q")); kw != "" {
			h, cleaned, err := s.guard.ForUser(r.Context(), principal, mountID, relPath, access.PermRead)
			if err != nil {
				s.writeErr(w, r, err)
				return
			}
			matches := searchEntries(r.Context(), h, cleaned, strings.ToLower(kw), 200)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{"query": kw, "entries": matches})
			return
		}
	}

	// Verify base mount access before delegating to webdav.Handler so 401 triggers Basic challenge.
	// Note: COPY reads the request URL (source) and writes Destination (checked in guardDAVFS.OpenFile).
	need := access.PermRead
	switch r.Method {
	case http.MethodPut, "MKCOL", "PROPPATCH", "LOCK", "UNLOCK":
		need = access.PermWrite
	case http.MethodDelete:
		need = access.PermDelete
	case "MOVE":
		need = access.PermWrite | access.PermDelete
	}
	if r.Method != http.MethodOptions {
		if _, _, err := s.guard.ForUser(r.Context(), principal, mountID, relPath, need); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}

	prefix := "/dav/" + mountID
	// Ensure trailing slash normalization matches webdav.Handler prefix expectation
	h := &webdav.Handler{
		Prefix:     prefix,
		FileSystem: &guardDAVFS{guard: s.guard, principal: principal, mountID: mountID},
		LockSystem: s.locks,
	}
	h.ServeHTTP(w, r)
}

func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrRateLimited), errors.Is(err, auth.ErrBanned):
		http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
	case errors.Is(err, access.ErrUnauthenticated):
		w.Header().Set("WWW-Authenticate", `Basic realm="Cubby WebDAV"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	case errors.Is(err, access.ErrForbidden), errors.Is(err, access.ErrReadOnly):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, access.ErrMountNotFound), errors.Is(err, vfs.ErrNotFound):
		http.NotFound(w, r)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func searchEntries(ctx context.Context, h *access.Handle, startDir, lowerKW string, maxResults int) []vfs.Entry {
	var out []vfs.Entry
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > 8 || len(out) >= maxResults || ctx.Err() != nil {
			return
		}
		entries, _, err := h.List(ctx, dir, "", 500)
		if err != nil {
			return
		}
		for _, e := range entries {
			if strings.Contains(strings.ToLower(e.Name), lowerKW) {
				out = append(out, e)
				if len(out) >= maxResults {
					return
				}
			}
			if e.IsDir {
				walk(e.Path, depth+1)
			}
		}
	}
	walk(startDir, 0)
	return out
}

// --- webdav.FileSystem adapter backed purely by access.Guard ---

type guardDAVFS struct {
	guard     *access.Guard
	principal access.Principal
	mountID   string
}

func (g *guardDAVFS) Mkdir(ctx context.Context, name string, perm os.FileMode) error {
	h, rel, err := g.guard.ForUser(ctx, g.principal, g.mountID, name, access.PermWrite)
	if err != nil {
		return mapDAVErr(err)
	}
	return mapDAVErr(h.Mkdir(ctx, rel))
}

func (g *guardDAVFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	isWrite := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0
	if isWrite {
		h, rel, err := g.guard.ForUser(ctx, g.principal, g.mountID, name, access.PermWrite)
		if err != nil {
			return nil, mapDAVErr(err)
		}
		wc, err := h.Create(ctx, rel, -1)
		if err != nil {
			return nil, mapDAVErr(err)
		}
		return &davWriteFile{wc: wc, name: path.Base(rel)}, nil
	}

	h, rel, err := g.guard.ForUser(ctx, g.principal, g.mountID, name, access.PermRead)
	if err != nil {
		return nil, mapDAVErr(err)
	}
	st, err := h.Stat(ctx, rel)
	if err != nil {
		return nil, mapDAVErr(err)
	}
	if st.IsDir {
		return &davDirFile{ctx: ctx, h: h, rel: rel, info: entryFileInfo{st}}, nil
	}
	rc, err := h.Open(ctx, rel)
	if err != nil {
		return nil, mapDAVErr(err)
	}
	return &davReadFile{rc: rc, info: entryFileInfo{st}}, nil
}

func (g *guardDAVFS) RemoveAll(ctx context.Context, name string) error {
	h, rel, err := g.guard.ForUser(ctx, g.principal, g.mountID, name, access.PermDelete)
	if err != nil {
		return mapDAVErr(err)
	}
	return mapDAVErr(h.Remove(ctx, rel, true))
}

func (g *guardDAVFS) Rename(ctx context.Context, oldName, newName string) error {
	h, oldRel, err := g.guard.ForUser(ctx, g.principal, g.mountID, oldName, access.PermWrite|access.PermDelete)
	if err != nil {
		return mapDAVErr(err)
	}
	_, newRel, err := g.guard.ForUser(ctx, g.principal, g.mountID, newName, access.PermWrite)
	if err != nil {
		return mapDAVErr(err)
	}
	return mapDAVErr(h.Rename(ctx, oldRel, newRel))
}

func (g *guardDAVFS) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	h, rel, err := g.guard.ForUser(ctx, g.principal, g.mountID, name, access.PermRead)
	if err != nil {
		return nil, mapDAVErr(err)
	}
	st, err := h.Stat(ctx, rel)
	if err != nil {
		return nil, mapDAVErr(err)
	}
	return entryFileInfo{st}, nil
}

func mapDAVErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, vfs.ErrNotFound) {
		return os.ErrNotExist
	}
	if errors.Is(err, vfs.ErrExist) {
		return os.ErrExist
	}
	if errors.Is(err, access.ErrForbidden) || errors.Is(err, access.ErrReadOnly) || errors.Is(err, access.ErrUnauthenticated) {
		return os.ErrPermission
	}
	return err
}

type entryFileInfo struct{ e vfs.Entry }

func (fi entryFileInfo) Name() string { return fi.e.Name }
func (fi entryFileInfo) Size() int64  { return fi.e.Size }
func (fi entryFileInfo) Mode() fs.FileMode {
	if fi.e.IsDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (fi entryFileInfo) ModTime() time.Time {
	if fi.e.ModTime.IsZero() {
		return time.Now()
	}
	return fi.e.ModTime
}
func (fi entryFileInfo) IsDir() bool { return fi.e.IsDir }
func (fi entryFileInfo) Sys() any    { return nil }

type davReadFile struct {
	rc   vfs.ReadSeekCloser
	info entryFileInfo
}

func (f *davReadFile) Read(p []byte) (int, error)         { return f.rc.Read(p) }
func (f *davReadFile) Seek(o int64, w int) (int64, error) { return f.rc.Seek(o, w) }
func (f *davReadFile) Close() error                       { return f.rc.Close() }
func (f *davReadFile) Write([]byte) (int, error)          { return 0, os.ErrPermission }
func (f *davReadFile) Readdir(int) ([]fs.FileInfo, error) { return nil, os.ErrInvalid }
func (f *davReadFile) Stat() (fs.FileInfo, error)         { return f.info, nil }

type davWriteFile struct {
	wc   io.WriteCloser
	name string
	size int64
}

func (f *davWriteFile) Write(p []byte) (int, error) {
	n, err := f.wc.Write(p)
	f.size += int64(n)
	return n, err
}
func (f *davWriteFile) Close() error                       { return f.wc.Close() }
func (f *davWriteFile) Read([]byte) (int, error)           { return 0, os.ErrPermission }
func (f *davWriteFile) Seek(int64, int) (int64, error)     { return 0, os.ErrInvalid }
func (f *davWriteFile) Readdir(int) ([]fs.FileInfo, error) { return nil, os.ErrInvalid }
func (f *davWriteFile) Stat() (fs.FileInfo, error) {
	return entryFileInfo{vfs.Entry{Name: f.name, Size: f.size, ModTime: time.Now()}}, nil
}

type davDirFile struct {
	ctx     context.Context
	h       *access.Handle
	rel     string
	info    entryFileInfo
	entries []fs.FileInfo
	loaded  bool
	pos     int
}

func (d *davDirFile) Close() error                   { return nil }
func (d *davDirFile) Read([]byte) (int, error)       { return 0, os.ErrInvalid }
func (d *davDirFile) Write([]byte) (int, error)      { return 0, os.ErrPermission }
func (d *davDirFile) Seek(int64, int) (int64, error) { return 0, os.ErrInvalid }
func (d *davDirFile) Stat() (fs.FileInfo, error)     { return d.info, nil }
func (d *davDirFile) Readdir(count int) ([]fs.FileInfo, error) {
	if !d.loaded {
		cursor := ""
		for {
			list, next, err := d.h.List(d.ctx, d.rel, cursor, 500)
			if err != nil {
				return nil, mapDAVErr(err)
			}
			for _, e := range list {
				d.entries = append(d.entries, entryFileInfo{e})
			}
			if next == "" {
				break
			}
			cursor = next
		}
		d.loaded = true
	}
	if count <= 0 {
		rem := d.entries[d.pos:]
		d.pos = len(d.entries)
		return rem, nil
	}
	if d.pos >= len(d.entries) {
		return nil, io.EOF
	}
	end := d.pos + count
	if end > len(d.entries) {
		end = len(d.entries)
	}
	out := d.entries[d.pos:end]
	d.pos = end
	return out, nil
}
