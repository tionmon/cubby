package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	maxReadTextBytes = 1024 * 1024 // 1 MiB cap for read_text_file
	maxSearchDepth   = 6
	maxSearchDirs    = 1000
)

type ctxKeyPrincipal struct{}

// FileSearchHit represents a single file or directory match returned by search_files.
type FileSearchHit struct {
	MountID string `json:"mount_id"`
	Path    string `json:"path"`
	Name    string `json:"name"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	Mime    string `json:"mime,omitempty"`
	ModTime int64  `json:"mod_time,omitempty"`
}

// FileSearcher provides optional indexed file search (e.g. SQLite FTS5 fileindex) for search_files.
type FileSearcher interface {
	Search(ctx context.Context, p access.Principal, mountID, query string, limit int) ([]FileSearchHit, error)
}

// FileSearchFunc adapts a plain function to FileSearcher.
type FileSearchFunc func(ctx context.Context, p access.Principal, mountID, query string, limit int) ([]FileSearchHit, error)

func (f FileSearchFunc) Search(ctx context.Context, p access.Principal, mountID, query string, limit int) ([]FileSearchHit, error) {
	return f(ctx, p, mountID, query, limit)
}

type Server struct {
	authSvc  *auth.Service
	guard    *access.Guard
	memoSvc  *memo.Service
	shareSvc *share.Service
	cfg      *config.Config
	handler  http.Handler

	mu           sync.RWMutex
	db           *store.DB
	fileSearcher FileSearcher
}

func New(cfg *config.Config, authSvc *auth.Service, guard *access.Guard, memoSvc *memo.Service, shareSvc *share.Service) *Server {
	s := &Server{
		authSvc:  authSvc,
		guard:    guard,
		memoSvc:  memoSvc,
		shareSvc: shareSvc,
		cfg:      cfg,
	}
	s.handler = mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, ok := r.Context().Value(ctxKeyPrincipal{}).(access.Principal)
		if !ok || p.IsAnonymous {
			return nil
		}
		return s.buildServerFor(p)
	}, nil)
	return s
}

// SetDB wires the optional SQLite store so tools such as list_stars can inspect user bookmarks.
func (s *Server) SetDB(db *store.DB) {
	s.mu.Lock()
	s.db = db
	s.mu.Unlock()
}

// SetFileSearcher wires an optional indexed file searcher (e.g. FTS5 fileindex) for search_files.
func (s *Server) SetFileSearcher(searcher FileSearcher) {
	s.mu.Lock()
	s.fileSearcher = searcher
	s.mu.Unlock()
}

// SetFileSearchFunc is a convenience wrapper around SetFileSearcher for inline adapter functions.
func (s *Server) SetFileSearchFunc(fn FileSearchFunc) {
	if fn == nil {
		s.SetFileSearcher(nil)
		return
	}
	s.SetFileSearcher(fn)
}

func (s *Server) getDB() *store.DB {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	return db
}

func (s *Server) getFileSearcher() FileSearcher {
	s.mu.RLock()
	fs := s.fileSearcher
	s.mu.RUnlock()
	return fs
}

// ServeHTTP enforces Bearer API token authentication with the "mcp" scope before handing off to StreamableHTTPHandler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(hdr, "Bearer ") {
		http.Error(w, "Bearer API token required", http.StatusUnauthorized)
		return
	}
	rawTok := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
	u, scopes, err := s.authSvc.ValidateAPIToken(r.Context(), rawTok)
	if err != nil || u == nil {
		http.Error(w, "invalid API token", http.StatusUnauthorized)
		return
	}
	p := access.Principal{
		UserID:   u.ID,
		Username: u.Username,
		Role:     u.Role,
		Scopes:   scopes,
		IP:       auth.ClientIP(r),
	}
	if !p.HasScope("mcp") {
		http.Error(w, "API token missing required 'mcp' scope", http.StatusForbidden)
		return
	}
	ctx := context.WithValue(r.Context(), ctxKeyPrincipal{}, p)
	s.handler.ServeHTTP(w, r.WithContext(ctx))
}

func jsonTextResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}, nil, nil
}

func (s *Server) buildServerFor(p access.Principal) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "cubby",
		Version: "0.1.0",
	}, nil)

	// 1. search_memos
	type searchMemosArgs struct {
		Query string `json:"query" jsonschema:"Search query (supports Chinese FTS5 trigram and short keywords)"`
		Tag   string `json:"tag,omitempty" jsonschema:"Optional tag filter without leading #"`
		Limit int    `json:"limit,omitempty" jsonschema:"Max memos to return (default 20)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search_memos",
		Description: "Search Cubby timeline memos by keyword or tag.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args searchMemosArgs) (*mcp.CallToolResult, any, error) {
		limit := args.Limit
		if limit <= 0 || limit > 50 {
			limit = 20
		}
		list, _, err := s.memoSvc.List(ctx, p, memo.ListOpts{
			Query: args.Query,
			Tag:   args.Tag,
			Limit: limit,
		})
		if err != nil {
			return nil, nil, err
		}
		return jsonTextResult(list)
	})

	// 2. create_memo
	type createMemoArgs struct {
		Content    string `json:"content" jsonschema:"Markdown content of the memo (may contain #tags)"`
		Visibility string `json:"visibility,omitempty" jsonschema:"Visibility: private, protected, or public (default private)"`
		Pinned     bool   `json:"pinned,omitempty" jsonschema:"Pin memo to top"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "create_memo",
		Description: "Create a new Markdown memo in Cubby.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args createMemoArgs) (*mcp.CallToolResult, any, error) {
		m, err := s.memoSvc.Create(ctx, p, memo.CreateReq{
			Content:    args.Content,
			Visibility: args.Visibility,
			Pinned:     args.Pinned,
		})
		if err != nil {
			return nil, nil, err
		}
		return jsonTextResult(m)
	})

	// 3. list_files
	type listFilesArgs struct {
		Mount string `json:"mount,omitempty" jsonschema:"Mount ID (omit to list available mounts)"`
		Path  string `json:"path,omitempty" jsonschema:"Directory path inside mount"`
		Limit int    `json:"limit,omitempty" jsonschema:"Max entries (default 100)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_files",
		Description: "List storage mounts or files inside a Cubby mount directory.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args listFilesArgs) (*mcp.CallToolResult, any, error) {
		if args.Mount == "" {
			mounts, err := s.guard.ListMountsForUser(ctx, p)
			if err != nil {
				return nil, nil, err
			}
			return jsonTextResult(mounts)
		}
		h, rel, err := s.guard.ForUser(ctx, p, args.Mount, args.Path, access.PermRead)
		if err != nil {
			return nil, nil, err
		}
		limit := args.Limit
		if limit <= 0 || limit > 200 {
			limit = 100
		}
		entries, next, err := h.List(ctx, rel, "", limit)
		if err != nil {
			return nil, nil, err
		}
		return jsonTextResult(map[string]any{"mount": args.Mount, "path": rel, "entries": entries, "next": next})
	})

	// 4. read_text_file (capped at 1 MiB)
	type readTextArgs struct {
		Mount string `json:"mount" jsonschema:"Mount ID"`
		Path  string `json:"path" jsonschema:"File path inside mount"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "read_text_file",
		Description: "Read a UTF-8 text file from an authorized Cubby mount (capped at 1 MiB).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args readTextArgs) (*mcp.CallToolResult, any, error) {
		h, rel, err := s.guard.ForUser(ctx, p, args.Mount, args.Path, access.PermRead)
		if err != nil {
			return nil, nil, err
		}
		st, err := h.Stat(ctx, rel)
		if err != nil {
			return nil, nil, err
		}
		if st.IsDir {
			return nil, nil, errors.New("path is a directory")
		}
		if st.Size > maxReadTextBytes {
			return nil, nil, fmt.Errorf("file size %d exceeds 1 MiB MCP read limit", st.Size)
		}
		rc, err := h.Open(ctx, rel)
		if err != nil {
			return nil, nil, err
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxReadTextBytes+1))
		if err != nil {
			return nil, nil, err
		}
		if len(data) > maxReadTextBytes {
			return nil, nil, errors.New("file exceeds 1 MiB MCP read limit")
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(data)}},
		}, nil, nil
	})

	// 5. share_text
	type shareTextArgs struct {
		Title         string `json:"title,omitempty" jsonschema:"Optional title"`
		Text          string `json:"text" jsonschema:"Text content to share via pickup code"`
		ExpireSeconds int64  `json:"expire_seconds,omitempty" jsonschema:"Expiration in seconds (default 86400)"`
		MaxDownloads  int64  `json:"max_downloads,omitempty" jsonschema:"Max retrieval count (0 = unlimited)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "share_text",
		Description: "Create a Cubby pickup code share containing text and return the code and link.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args shareTextArgs) (*mcp.CallToolResult, any, error) {
		exp := args.ExpireSeconds
		if exp <= 0 {
			exp = 24 * 3600
		}
		sh, err := s.shareSvc.Create(ctx, p, share.CreateReq{
			Kind:          "code",
			Title:         args.Title,
			TextContent:   args.Text,
			ExpireSeconds: exp,
			MaxDownloads:  args.MaxDownloads,
		})
		if err != nil {
			return nil, nil, err
		}
		return jsonTextResult(map[string]any{
			"id":             sh.ID,
			"code":           sh.Code,
			"code_formatted": sh.CodeFormatted,
			"pickup_url":     s.joinPublic("/c?code=" + sh.Code),
			"share_url":      s.joinPublic("/s/" + sh.ID),
			"expires_at":     sh.ExpiresAt,
		})
	})

	// 6. share_file
	type shareFileArgs struct {
		Mount         string `json:"mount" jsonschema:"Mount ID"`
		Path          string `json:"path" jsonschema:"File or directory path inside mount"`
		Kind          string `json:"kind,omitempty" jsonschema:"code (pickup code, default) or link"`
		Title         string `json:"title,omitempty" jsonschema:"Optional title"`
		ExpireSeconds int64  `json:"expire_seconds,omitempty" jsonschema:"Expiration in seconds (default 86400)"`
		MaxDownloads  int64  `json:"max_downloads,omitempty" jsonschema:"Max download count"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "share_file",
		Description: "Create a pickup code or share link for a file or directory on a Cubby mount.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args shareFileArgs) (*mcp.CallToolResult, any, error) {
		kind := args.Kind
		if kind == "" {
			kind = "code"
		}
		exp := args.ExpireSeconds
		if exp <= 0 {
			exp = 24 * 3600
		}
		sh, err := s.shareSvc.Create(ctx, p, share.CreateReq{
			Kind:          kind,
			Title:         args.Title,
			MountID:       args.Mount,
			Path:          args.Path,
			ExpireSeconds: exp,
			MaxDownloads:  args.MaxDownloads,
		})
		if err != nil {
			return nil, nil, err
		}
		res := map[string]any{
			"id":         sh.ID,
			"kind":       sh.Kind,
			"share_url":  s.joinPublic("/s/" + sh.ID),
			"expires_at": sh.ExpiresAt,
		}
		if sh.Code != "" {
			res["code"] = sh.Code
			res["code_formatted"] = sh.CodeFormatted
			res["pickup_url"] = s.joinPublic("/c?code=" + sh.Code)
		}
		return jsonTextResult(res)
	})

	// 7. list_inbox (paged + searchable)
	type listInboxArgs struct {
		Source string `json:"source,omitempty" jsonschema:"Optional filter: dropzone, localsend, or guest"`
		Query  string `json:"query,omitempty" jsonschema:"Optional keyword filter matching filename, sender, or note"`
		Limit  int    `json:"limit,omitempty" jsonschema:"Max items to return (default 30, max 200)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_inbox",
		Description: "List items received in the Cubby unified Inbox (dropzone, LocalSend, guest sends).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args listInboxArgs) (*mcp.CallToolResult, any, error) {
		if p.IsAnonymous || p.UserID <= 0 {
			return nil, nil, access.ErrUnauthenticated
		}
		if !p.HasScope("shares") && !p.HasScope("mcp") {
			return nil, nil, access.ErrForbidden
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 30
		}
		if limit > 200 {
			limit = 200
		}
		items, total, hasMore, err := s.shareSvc.ListInboxPaged(ctx, p.UserID, p.IsAdmin(), share.ListInboxOpts{
			Source: strings.TrimSpace(args.Source),
			Query:  strings.TrimSpace(args.Query),
			Limit:  limit,
		})
		if err != nil {
			return nil, nil, err
		}
		if items == nil {
			items = []share.InboxItem{}
		}
		return jsonTextResult(map[string]any{
			"items":    items,
			"total":    total,
			"has_more": hasMore,
		})
	})

	// 8. get_direct_link
	type getDirectLinkArgs struct {
		MountID string `json:"mount_id" jsonschema:"Mount ID containing the file"`
		Path    string `json:"path" jsonschema:"File path inside the mount"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_direct_link",
		Description: "Mint or reuse a permanent direct raw link (/r/{token}/{filename}) and Markdown snippet for a file.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args getDirectLinkArgs) (*mcp.CallToolResult, any, error) {
		if p.IsAnonymous || p.UserID <= 0 {
			return nil, nil, access.ErrUnauthenticated
		}
		if !p.HasScope("shares") && !p.HasScope("mcp") {
			return nil, nil, access.ErrForbidden
		}
		mountID := strings.TrimSpace(args.MountID)
		filePath := strings.TrimSpace(args.Path)
		if mountID == "" || filePath == "" {
			return nil, nil, errors.New("mount_id and path are required")
		}
		sh, err := s.shareSvc.EnsureDirectLink(ctx, p, mountID, filePath)
		if err != nil {
			return nil, nil, err
		}
		token := sh.ID
		if sh.Slug != "" {
			token = sh.Slug
		}
		filename := sh.Title
		mimeType := ""
		if len(sh.Items) == 1 {
			if sh.Items[0].Name != "" {
				filename = sh.Items[0].Name
			}
			mimeType = sh.Items[0].Mime
		}
		rawPath := "/r/" + url.PathEscape(token)
		if sh.Slug == "" || !strings.Contains(sh.Slug, ".") {
			rawPath += "/" + url.PathEscape(filename)
		}
		rawURL := s.joinPublic(rawPath)
		markdown := formatDirectMarkdown(filename, rawURL, mimeType)
		return jsonTextResult(map[string]any{
			"raw_url":  rawURL,
			"markdown": markdown,
			"filename": filename,
			"share_id": sh.ID,
		})
	})

	// 9. list_stars
	type listStarsArgs struct {
		GroupName string `json:"group_name,omitempty" jsonschema:"Optional star group name filter"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_stars",
		Description: "List the current user's starred (bookmarked) files and star groups.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args listStarsArgs) (*mcp.CallToolResult, any, error) {
		if p.IsAnonymous || p.UserID <= 0 {
			return nil, nil, access.ErrUnauthenticated
		}
		if !p.HasScope("files:read") && !p.HasScope("mcp") {
			return nil, nil, access.ErrForbidden
		}
		db := s.getDB()
		if db == nil {
			return nil, nil, errors.New("stars store is not configured")
		}
		allStars, err := db.ListStars(ctx, p.UserID)
		if err != nil {
			return nil, nil, err
		}
		groups, err := db.ListStarGroups(ctx, p.UserID)
		if err != nil {
			return nil, nil, err
		}
		if groups == nil {
			groups = []string{}
		}
		filterGroup := strings.TrimSpace(args.GroupName)
		filtered := make([]store.StarItem, 0, len(allStars))
		for _, st := range allStars {
			if filterGroup != "" && st.GroupName != filterGroup {
				continue
			}
			if s.guard != nil {
				if _, _, err := s.guard.ForUser(ctx, p, st.MountID, st.Path, access.PermRead); err != nil {
					continue
				}
			}
			filtered = append(filtered, st)
		}
		return jsonTextResult(map[string]any{
			"stars":  filtered,
			"groups": groups,
		})
	})

	// 10. list_memo_tags
	type listMemoTagsArgs struct{}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_memo_tags",
		Description: "List all #tags and their counts in the user's Cubby memos knowledge base.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ listMemoTagsArgs) (*mcp.CallToolResult, any, error) {
		if p.IsAnonymous || p.UserID <= 0 {
			return nil, nil, access.ErrUnauthenticated
		}
		if !p.HasScope("memos") && !p.HasScope("mcp") {
			return nil, nil, access.ErrForbidden
		}
		tags, err := s.memoSvc.ListTags(ctx, p)
		if err != nil {
			return nil, nil, err
		}
		if tags == nil {
			tags = []memo.TagCount{}
		}
		return jsonTextResult(map[string]any{
			"tags": tags,
		})
	})

	// 11. search_files
	type searchFilesArgs struct {
		Query   string `json:"query" jsonschema:"Filename or path search query"`
		MountID string `json:"mount_id,omitempty" jsonschema:"Optional mount ID to restrict search to"`
		Limit   int    `json:"limit,omitempty" jsonschema:"Max hits to return (default 50, max 200)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search_files",
		Description: "Search files across authorized Cubby mounts using the FTS5 file index when available, or a bounded directory walk fallback.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args searchFilesArgs) (*mcp.CallToolResult, any, error) {
		if p.IsAnonymous || p.UserID <= 0 {
			return nil, nil, access.ErrUnauthenticated
		}
		if !p.HasScope("files:read") && !p.HasScope("mcp") {
			return nil, nil, access.ErrForbidden
		}
		query := strings.TrimSpace(args.Query)
		if query == "" {
			return nil, nil, errors.New("query is required")
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		mountID := strings.TrimSpace(args.MountID)

		hits, indexed, err := s.searchFilesForUser(ctx, p, mountID, query, limit)
		if err != nil {
			return nil, nil, err
		}
		return jsonTextResult(map[string]any{
			"query":   query,
			"mount":   mountID,
			"indexed": indexed,
			"hits":    hits,
		})
	})

	return srv
}

func (s *Server) searchFilesForUser(ctx context.Context, p access.Principal, mountID, query string, limit int) ([]FileSearchHit, bool, error) {
	if searcher := s.getFileSearcher(); searcher != nil {
		if mountID != "" && s.guard != nil {
			mounts, err := s.guard.ListMountsForUser(ctx, p)
			if err != nil {
				return nil, true, err
			}
			allowed := false
			for _, m := range mounts {
				if m.ID == mountID {
					allowed = true
					break
				}
			}
			if !allowed {
				return nil, true, access.ErrForbidden
			}
		}
		rawHits, err := searcher.Search(ctx, p, mountID, query, limit)
		if err != nil {
			return nil, true, err
		}
		hits := make([]FileSearchHit, 0, len(rawHits))
		for _, hit := range rawHits {
			if mountID != "" && hit.MountID != mountID {
				continue
			}
			if s.guard != nil {
				if _, _, err := s.guard.ForUser(ctx, p, hit.MountID, hit.Path, access.PermRead); err != nil {
					continue
				}
			}
			hits = append(hits, hit)
			if len(hits) >= limit {
				break
			}
		}
		return hits, true, nil
	}

	// Fallback: bounded directory walk through Guard (max depth 6), strictly enforcing ACLs.
	lowerQ := strings.ToLower(query)
	hits := make([]FileSearchHit, 0, 16)
	if mountID != "" {
		h, _, err := s.guard.ForUser(ctx, p, mountID, "", access.PermRead)
		if err != nil {
			return nil, false, err
		}
		hits = walkSearchMount(ctx, mountID, h, lowerQ, limit)
		return hits, false, nil
	}

	mounts, err := s.guard.ListMountsForUser(ctx, p)
	if err != nil {
		return nil, false, err
	}
	for _, m := range mounts {
		remaining := limit - len(hits)
		if remaining <= 0 || ctx.Err() != nil {
			break
		}
		h, _, err := s.guard.ForUser(ctx, p, m.ID, "", access.PermRead)
		if err != nil {
			continue
		}
		found := walkSearchMount(ctx, m.ID, h, lowerQ, remaining)
		hits = append(hits, found...)
	}
	return hits, false, nil
}

func walkSearchMount(ctx context.Context, mountID string, h *access.Handle, lowerKW string, maxResults int) []FileSearchHit {
	out := make([]FileSearchHit, 0, 16)
	dirsVisited := 0

	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > maxSearchDepth || len(out) >= maxResults || dirsVisited >= maxSearchDirs || ctx.Err() != nil {
			return
		}
		dirsVisited++
		cursor := ""
		for page := 0; page < 10; page++ {
			entries, next, err := h.List(ctx, dir, cursor, 500)
			if err != nil {
				return
			}
			for _, e := range entries {
				if strings.Contains(strings.ToLower(e.Name), lowerKW) || strings.Contains(strings.ToLower(e.Path), lowerKW) {
					var mod int64
					if !e.ModTime.IsZero() {
						mod = e.ModTime.Unix()
					}
					out = append(out, FileSearchHit{
						MountID: mountID,
						Path:    e.Path,
						Name:    e.Name,
						IsDir:   e.IsDir,
						Size:    e.Size,
						Mime:    e.Mime,
						ModTime: mod,
					})
					if len(out) >= maxResults {
						return
					}
				}
				if e.IsDir && !e.IsSymlink {
					walk(e.Path, depth+1)
					if len(out) >= maxResults || dirsVisited >= maxSearchDirs {
						return
					}
				}
			}
			if next == "" {
				break
			}
			cursor = next
		}
	}
	walk("", 0)
	return out
}

func formatDirectMarkdown(filename, rawURL, mimeType string) string {
	if mimeType == "" {
		mimeType = vfs.GuessMime(filename)
	}
	safeLabel := strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`).Replace(filename)
	safeURL := strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29").Replace(rawURL)
	isMedia := (strings.HasPrefix(mimeType, "image/") && mimeType != "image/svg+xml") ||
		strings.HasPrefix(mimeType, "video/") ||
		strings.HasPrefix(mimeType, "audio/")
	if isMedia {
		return fmt.Sprintf("![%s](%s)", safeLabel, safeURL)
	}
	return fmt.Sprintf("[%s](%s)", safeLabel, safeURL)
}

func (s *Server) joinPublic(p string) string {
	if s.cfg != nil && s.cfg.PublicURL != "" {
		return strings.TrimRight(s.cfg.PublicURL, "/") + p
	}
	return p
}
