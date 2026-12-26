package vfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/studio-b12/gowebdav"
)

type WebDAVConfig struct {
	URL    string
	User   string
	Pass   string
	Prefix string
}

type WebDAVFS struct {
	client  *gowebdav.Client
	httpCli *http.Client
	baseURL string
	user    string
	pass    string
	prefix  string
}

func NewWebDAV(cfg WebDAVConfig) (*WebDAVFS, error) {
	if cfg.URL == "" {
		return nil, errors.New("webdav: url is required")
	}
	base := strings.TrimRight(cfg.URL, "/")
	c := gowebdav.NewClient(base, cfg.User, cfg.Pass)
	c.SetTimeout(60 * time.Second)
	return &WebDAVFS{
		client:  c,
		httpCli: &http.Client{Timeout: 0},
		baseURL: base,
		user:    cfg.User,
		pass:    cfg.Pass,
		prefix:  strings.Trim(cfg.Prefix, "/"),
	}, nil
}

func (w *WebDAVFS) Close() error { return nil }

func (w *WebDAVFS) Caps() Caps {
	return Caps{
		Presign:    false,
		ServerCopy: true,
		Rename:     true,
		Thumbnails: false,
	}
}

func (w *WebDAVFS) remotePath(rel string) string {
	var joined string
	if w.prefix != "" && rel != "" {
		joined = "/" + w.prefix + "/" + rel
	} else if w.prefix != "" {
		joined = "/" + w.prefix
	} else if rel != "" {
		joined = "/" + rel
	} else {
		joined = "/"
	}
	return joined
}

func (w *WebDAVFS) List(ctx context.Context, dir string, cursor string, limit int) ([]Entry, string, error) {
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
	infos, err := w.client.ReadDir(w.remotePath(rel))
	if err != nil {
		return nil, "", err
	}
	entries := make([]Entry, 0, len(infos))
	for _, info := range infos {
		name := info.Name()
		if name == "" || name == "." || name == ".." {
			continue
		}
		e := Entry{
			Name:    name,
			Path:    joinRel(rel, name),
			Size:    info.Size(),
			ModTime: info.ModTime(),
			IsDir:   info.IsDir(),
		}
		if !e.IsDir {
			e.Mime = GuessMime(name)
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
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

func (w *WebDAVFS) Stat(ctx context.Context, p string) (Entry, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return Entry{}, err
	}
	if rel == "" {
		return Entry{Name: "/", Path: "", IsDir: true}, nil
	}
	info, err := w.client.Stat(w.remotePath(rel))
	if err != nil {
		return Entry{}, ErrNotFound
	}
	e := Entry{
		Name:    path.Base(rel),
		Path:    rel,
		Size:    info.Size(),
		ModTime: info.ModTime(),
		IsDir:   info.IsDir(),
	}
	if !e.IsDir {
		e.Mime = GuessMime(e.Name)
	}
	return e, nil
}

type httpRangeReader struct {
	ctx    context.Context
	cli    *http.Client
	url    string
	user   string
	pass   string
	size   int64
	offset int64
	body   io.ReadCloser
}

func (r *httpRangeReader) openStream() error {
	if r.body != nil {
		return nil
	}
	if r.offset >= r.size && r.size > 0 {
		return io.EOF
	}
	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return err
	}
	if r.user != "" || r.pass != "" {
		req.SetBasicAuth(r.user, r.pass)
	}
	if r.offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", r.offset))
	}
	resp, err := r.cli.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return ErrNotFound
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && r.offset > 0 {
			return io.EOF
		}
		return fmt.Errorf("webdav upstream HTTP %d", resp.StatusCode)
	}
	if r.offset > 0 && resp.StatusCode == http.StatusOK {
		if _, err := io.CopyN(io.Discard, resp.Body, r.offset); err != nil {
			_ = resp.Body.Close()
			if errors.Is(err, io.EOF) {
				return io.EOF
			}
			return fmt.Errorf("webdav range discard failed: %w", err)
		}
	}
	r.body = resp.Body
	return nil
}

func (r *httpRangeReader) Read(p []byte) (int, error) {
	if err := r.openStream(); err != nil {
		return 0, err
	}
	n, err := r.body.Read(p)
	r.offset += int64(n)
	return n, err
}

func (r *httpRangeReader) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.offset + offset
	case io.SeekEnd:
		next = r.size + offset
	default:
		return 0, errors.New("webdav: invalid whence")
	}
	if next < 0 {
		return 0, errors.New("webdav: negative seek")
	}
	if next != r.offset && r.body != nil {
		_ = r.body.Close()
		r.body = nil
	}
	r.offset = next
	return r.offset, nil
}

func (r *httpRangeReader) Close() error {
	if r.body != nil {
		err := r.body.Close()
		r.body = nil
		return err
	}
	return nil
}

func (w *WebDAVFS) Open(ctx context.Context, p string) (ReadSeekCloser, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, ErrIsDir
	}
	st, err := w.Stat(ctx, rel)
	if err != nil {
		return nil, err
	}
	if st.IsDir {
		return nil, ErrIsDir
	}
	escaped := (&url.URL{Path: w.remotePath(rel)}).EscapedPath()
	return &httpRangeReader{
		ctx:  ctx,
		cli:  w.httpCli,
		url:  w.baseURL + escaped,
		user: w.user,
		pass: w.pass,
		size: st.Size,
	}, nil
}

func (w *WebDAVFS) Create(ctx context.Context, p string, size int64) (io.WriteCloser, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, ErrInvalidPath
	}
	remote := w.remotePath(rel)
	if parent := path.Dir(remote); parent != "" && parent != "/" && parent != "." {
		if err := w.client.MkdirAll(parent, 0o755); err != nil {
			return nil, err
		}
	}
	escaped := (&url.URL{Path: remote}).EscapedPath()
	targetURL := w.baseURL + escaped
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var body io.Reader = pr
		if size == 0 {
			_, _ = io.Copy(io.Discard, pr)
			body = http.NoBody
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, body)
		if reqErr != nil {
			_ = pr.CloseWithError(reqErr)
			done <- reqErr
			return
		}
		if size >= 0 {
			req.ContentLength = size
		}
		if w.user != "" || w.pass != "" {
			req.SetBasicAuth(w.user, w.pass)
		}
		// Stream via w.httpCli (no total request timeout) so long uploads never abort at 60s.
		resp, doErr := w.httpCli.Do(req)
		if doErr != nil {
			_ = pr.CloseWithError(doErr)
			done <- doErr
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		var werr error
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
			werr = fmt.Errorf("webdav put HTTP %d", resp.StatusCode)
		}
		_ = pr.CloseWithError(werr)
		done <- werr
	}()
	return &pipeWriteCloser{pw: pw, done: done}, nil
}

func (w *WebDAVFS) Mkdir(ctx context.Context, p string) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	return w.client.MkdirAll(w.remotePath(rel), 0o755)
}

func (w *WebDAVFS) Remove(ctx context.Context, p string, recursive bool) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return fmt.Errorf("%w: cannot remove root", ErrInvalidPath)
	}
	return w.client.RemoveAll(w.remotePath(rel))
}

func (w *WebDAVFS) Rename(ctx context.Context, from, to string) error {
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
		return fmt.Errorf("%w: cannot rename path into itself", ErrInvalidPath)
	}
	return w.client.Rename(w.remotePath(src), w.remotePath(dst), true)
}

func (w *WebDAVFS) Copy(ctx context.Context, from, to string) error {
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
	return w.client.Copy(w.remotePath(src), w.remotePath(dst), true)
}
