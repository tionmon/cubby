package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/davserver"
	"github.com/fipot/cubby/internal/fetchurl"
	"github.com/fipot/cubby/internal/fileindex"
	"github.com/fipot/cubby/internal/imgbed"
	"github.com/fipot/cubby/internal/localsend"
	"github.com/fipot/cubby/internal/mcpserver"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/thumb"
	"github.com/fipot/cubby/internal/trash"
	"github.com/fipot/cubby/internal/upload"
	"github.com/fipot/cubby/internal/versions"
	"github.com/fipot/cubby/internal/vfs"
	"github.com/fipot/cubby/internal/webassets"
	"github.com/fipot/cubby/internal/webdrop"
)

type Server struct {
	cfg        *config.Config
	db         *store.DB
	authSvc    *auth.Service
	oidcMgr    *auth.OIDCManager
	guard      *access.Guard
	shareSvc   *share.Service
	memoSvc    *memo.Service
	tusSvc     *upload.Service
	thumbSvc   *thumb.Service
	davSrv     *davserver.Server
	mcpSrv     *mcpserver.Server
	lanSvc     *localsend.Service
	trashSvc   *trash.Service
	verSvc     *versions.Service
	fileIndex  *fileindex.Service
	imgBedSvc  *imgbed.Service
	fetchSvc   *fetchurl.Service
	webDropHub *webdrop.Hub
	assets     *webassets.Handler
	version    string
	startedAt  time.Time

	activeDownloads atomic.Int64
	mux             *http.ServeMux
	handler         http.Handler
}

type Deps struct {
	Config    *config.Config
	DB        *store.DB
	Auth      *auth.Service
	OIDC      *auth.OIDCManager
	Guard     *access.Guard
	Share     *share.Service
	Memo      *memo.Service
	Upload    *upload.Service
	Thumb     *thumb.Service
	DAV       *davserver.Server
	MCP       *mcpserver.Server
	LocalSend *localsend.Service
	Trash     *trash.Service
	Versions  *versions.Service
	FileIndex *fileindex.Service
	ImgBed    *imgbed.Service
	FetchURL  *fetchurl.Service
	WebDrop   *webdrop.Hub
	Assets    *webassets.Handler
	Version   string
}

func New(d Deps) *Server {
	s := &Server{
		cfg:        d.Config,
		db:         d.DB,
		authSvc:    d.Auth,
		oidcMgr:    d.OIDC,
		guard:      d.Guard,
		shareSvc:   d.Share,
		memoSvc:    d.Memo,
		tusSvc:     d.Upload,
		thumbSvc:   d.Thumb,
		davSrv:     d.DAV,
		mcpSrv:     d.MCP,
		lanSvc:     d.LocalSend,
		trashSvc:   d.Trash,
		verSvc:     d.Versions,
		fileIndex:  d.FileIndex,
		imgBedSvc:  d.ImgBed,
		fetchSvc:   d.FetchURL,
		webDropHub: d.WebDrop,
		assets:     d.Assets,
		version:    d.Version,
		startedAt:  time.Now(),
		mux:        http.NewServeMux(),
	}
	if s.version == "" {
		s.version = "0.1.0"
	}
	s.wireUploadHook()
	s.registerRoutes()
	s.handler = s.withMiddleware(s.mux)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) wireUploadHook() {
	if s.tusSvc == nil || s.shareSvc == nil {
		return
	}
	s.tusSvc.OnComplete = func(ctx context.Context, m *upload.UploadMeta, size int64) (map[string]any, error) {
		switch m.Target {
		case "dropzone":
			var ownerID *int64
			_, sa, err := s.guard.ForShare(ctx, m.Token, m.UnlockSig, "", access.PermWrite)
			if err == nil && sa != nil {
				ownerID = sa.OwnerID
			}
			it, err := s.shareSvc.AddInboxItem(ctx, share.InboxItem{
				Source:  "dropzone",
				ShareID: m.ShareID,
				Sender:  m.Sender,
				Note:    m.Note,
				MountID: m.FinalMount,
				Path:    m.FinalPath,
				Name:    m.Filename,
				Size:    size,
				Mime:    vfs.GuessMime(m.Filename),
				OwnerID: ownerID,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"inbox_id": it.ID, "delivered": true}, nil
		case "share":
			item, err := s.shareSvc.RecordManagedItem(ctx, m.ShareID, m.FinalPath, m.Filename, size)
			if err != nil {
				return nil, err
			}
			return map[string]any{"item": item}, nil
		case "memo":
			return map[string]any{
				"mount_id": m.FinalMount,
				"path":     m.FinalPath,
				"name":     m.Filename,
				"size":     size,
				"mime":     vfs.GuessMime(m.Filename),
			}, nil
		default:
			if s.fileIndex != nil && m.FinalMount != "" && m.FinalPath != "" {
				_ = s.fileIndex.UpsertPath(ctx, m.FinalMount, m.FinalPath, path.Base(m.FinalPath), false, size, vfs.GuessMime(m.FinalPath), time.Now().Unix())
			}
			return map[string]any{
				"mount_id": m.FinalMount,
				"path":     m.FinalPath,
				"size":     size,
			}, nil
		}
	}
}

func (s *Server) registerRoutes() {
	m := s.mux

	// Auth
	m.HandleFunc("POST /api/auth/login", s.handleLogin)
	m.HandleFunc("POST /api/auth/logout", s.handleLogout)
	m.HandleFunc("GET /api/auth/me", s.handleMe)
	m.HandleFunc("POST /api/auth/setup", s.handleSetup)
	m.HandleFunc("GET /api/auth/oidc/login", s.handleOIDCLogin)
	m.HandleFunc("GET /api/auth/oidc/callback", s.handleOIDCCallback)

	// Files & Mounts
	m.HandleFunc("GET /api/mounts", s.handleListMounts)
	m.HandleFunc("GET /api/fs/{m}/list", s.handleFSList)
	m.HandleFunc("GET /api/fs/{m}/stat", s.handleFSStat)
	m.HandleFunc("GET /api/fs/{m}/raw", s.handleFSRaw)
	m.HandleFunc("GET /api/fs/{m}/thumb", s.handleFSThumb)
	m.HandleFunc("GET /api/fs/{m}/search", s.handleFSSearch)
	m.HandleFunc("GET /api/fs/{m}/zip", s.handleFSZip)
	m.HandleFunc("POST /api/fs/{m}/mkdir", s.handleFSMkdir)
	m.HandleFunc("POST /api/fs/{m}/move", s.handleFSMove)
	m.HandleFunc("POST /api/fs/{m}/copy", s.handleFSCopy)
	m.HandleFunc("POST /api/fs/{m}/delete", s.handleFSDelete)
	m.HandleFunc("POST /api/fs/{m}/presign", s.handleFSPresign)
	m.HandleFunc("PUT /api/fs/{m}/file", s.handleFSPutFile)

	// tus 1.0 Uploads
	m.HandleFunc("OPTIONS /api/uploads", s.handleTusOptions)
	m.HandleFunc("POST /api/uploads", s.handleTusCreate)
	m.HandleFunc("HEAD /api/uploads/{id}", s.handleTusHead)
	m.HandleFunc("PATCH /api/uploads/{id}", s.handleTusPatch)
	m.HandleFunc("DELETE /api/uploads/{id}", s.handleTusDelete)

	// Personal
	m.HandleFunc("GET /api/me/stars", s.handleListStars)
	m.HandleFunc("PUT /api/me/stars", s.handleAddStar)
	m.HandleFunc("PATCH /api/me/stars", s.handleMoveStar)
	m.HandleFunc("DELETE /api/me/stars", s.handleRemoveStar)
	m.HandleFunc("POST /api/me/star-groups", s.handleCreateStarGroup)
	m.HandleFunc("PATCH /api/me/star-groups", s.handleRenameStarGroup)
	m.HandleFunc("DELETE /api/me/star-groups", s.handleDeleteStarGroup)
	m.HandleFunc("GET /api/me/recents", s.handleListRecents)
	m.HandleFunc("GET /api/me/tokens", s.handleListTokens)
	m.HandleFunc("POST /api/me/tokens", s.handleCreateToken)
	m.HandleFunc("DELETE /api/me/tokens/{id}", s.handleDeleteToken)

	// Shares & Inbox
	m.HandleFunc("GET /api/shares", s.handleListShares)
	m.HandleFunc("POST /api/shares", s.handleCreateShare)
	m.HandleFunc("POST /api/shares/direct", s.handleEnsureDirectShare)
	m.HandleFunc("PATCH /api/shares/{id}", s.handleUpdateShare)
	m.HandleFunc("DELETE /api/shares/{id}", s.handleDeleteShare)
	m.HandleFunc("POST /api/shares/{id}/upload", s.handleShareDirectUpload)

	m.HandleFunc("GET /api/inbox", s.handleListInbox)
	m.HandleFunc("POST /api/inbox/{id}/read", s.handleMarkInboxRead)
	m.HandleFunc("DELETE /api/inbox/{id}", s.handleDeleteInbox)
	m.HandleFunc("POST /api/inbox/{id}/archive", s.handleArchiveInbox)
	m.HandleFunc("POST /api/inbox/{id}/attach", s.handleAttachInbox)

	// Public Share / Pickup / Dropzone / Public Memo
	m.HandleFunc("POST /api/public/pickup", s.handlePublicPickup)
	m.HandleFunc("GET /api/public/s/{token}", s.handlePublicShareInfo)
	m.HandleFunc("POST /api/public/s/{token}/unlock", s.handlePublicShareUnlock)
	m.HandleFunc("GET /api/public/s/{token}/list", s.handlePublicShareList)
	m.HandleFunc("GET /api/public/s/{token}/file/{item}", s.handlePublicShareItem)
	m.HandleFunc("GET /api/public/s/{token}/raw", s.handlePublicShareDirFile)
	m.HandleFunc("GET /api/public/s/{token}/zip", s.handlePublicShareZip)
	m.HandleFunc("POST /api/public/send", s.handlePublicGuestSend)
	m.HandleFunc("GET /api/public/d/{token}", s.handlePublicDropzoneInfo)
	m.HandleFunc("POST /api/public/d/{token}/submit", s.handlePublicDropzoneSubmit)
	m.HandleFunc("GET /api/public/memos/{uid}", s.handlePublicMemo)
	m.HandleFunc("GET /api/public/memos/{uid}/raw", s.handlePublicMemoRaw)
	m.HandleFunc("GET /api/public/memos/{uid}/att/{id}", s.handlePublicMemoAttachment)
	// Direct memo URL: serves raw Markdown for .md suffix / ?raw=1 / AI agents (curl/fetch), SPA page for browsers
	m.HandleFunc("GET /m/{uid}", s.handleDirectMemoPage)
	// Direct file raw URL (/r/{token} and /r/{token}/{filename}) for AI Agent scripts, curl, and Markdown image/video/audio embedding
	m.HandleFunc("GET /r/{token}", s.handleDirectFileRaw)
	m.HandleFunc("GET /r/{token}/{name}", s.handleDirectFileRaw)
	// AI Agent discovery index
	m.HandleFunc("GET /llms.txt", s.handleLLMsTxt)

	// Soft Trash, File/Memo Versions, Full-Disk FTS5 Index, PicGo/ShareX Image Bed, URL Fetch, Browser WebDrop
	m.HandleFunc("GET /api/trash", s.handleListTrash)
	m.HandleFunc("POST /api/trash/{id}/restore", s.handleRestoreTrash)
	m.HandleFunc("DELETE /api/trash/{id}", s.handleDeleteTrash)
	m.HandleFunc("POST /api/trash/empty", s.handleEmptyTrash)

	m.HandleFunc("GET /api/versions/file", s.handleListFileVersions)
	m.HandleFunc("GET /api/versions/file/{id}", s.handleGetFileVersion)
	m.HandleFunc("POST /api/versions/file/{id}/restore", s.handleRestoreFileVersion)
	m.HandleFunc("GET /api/versions/memo/{id}", s.handleListMemoVersions)
	m.HandleFunc("POST /api/versions/memo/{id}/{vid}/restore", s.handleRestoreMemoVersion)

	m.HandleFunc("GET /api/index/stats", s.handleIndexStats)
	m.HandleFunc("POST /api/index/reindex", s.handleTriggerReindex)

	m.HandleFunc("POST /api/upload/image", s.handleUploadImage)
	m.HandleFunc("POST /api/fs/{m}/fetch", s.handleFetchURL)
	m.HandleFunc("GET /api/fetch/tasks", s.handleListFetchTasks)
	m.HandleFunc("GET /api/fetch/jobs", s.handleListFetchJobs)
	m.HandleFunc("POST /api/fetch/jobs", s.handleCreateFetchJob)
	m.HandleFunc("PATCH /api/fetch/jobs/{id}", s.handleUpdateFetchJob)
	m.HandleFunc("DELETE /api/fetch/jobs/{id}", s.handleDeleteFetchJob)
	m.HandleFunc("POST /api/fetch/jobs/{id}/run", s.handleRunFetchJob)
	m.HandleFunc("GET /api/fetch/runs", s.handleListFetchRuns)

	m.HandleFunc("GET /api/drop/events", s.handleDropEvents)
	m.HandleFunc("POST /api/drop/text", s.handleDropText)
	m.HandleFunc("POST /api/drop/upload", s.handleDropUpload)
	m.HandleFunc("GET /api/drop/download/{id}", s.handleDropDownload)

	// Memos & Search
	m.HandleFunc("GET /api/memos", s.handleListMemos)
	m.HandleFunc("POST /api/memos", s.handleCreateMemo)
	m.HandleFunc("PATCH /api/memos/{id}", s.handleUpdateMemo)
	m.HandleFunc("DELETE /api/memos/{id}", s.handleDeleteMemo)
	m.HandleFunc("POST /api/memos/{id}/share", s.handleShareMemo)
	m.HandleFunc("POST /api/memos/upload", s.handleMemoUpload)
	m.HandleFunc("GET /api/memos/att/{id}", s.handleMemoAttachment)
	m.HandleFunc("GET /api/memos/tags", s.handleMemoTags)
	m.HandleFunc("GET /api/search", s.handleGlobalSearch)

	// LAN / LocalSend
	m.HandleFunc("GET /api/lan/devices", s.handleLANDevices)
	m.HandleFunc("POST /api/lan/devices", s.handleLANAddPeer)
	m.HandleFunc("DELETE /api/lan/devices/{id}", s.handleLANDeletePeer)
	m.HandleFunc("POST /api/lan/scan", s.handleLANScan)
	m.HandleFunc("GET /api/lan/events", s.handleLANEvents)
	m.HandleFunc("POST /api/lan/send", s.handleLANSend)
	m.HandleFunc("POST /api/lan/send-text", s.handleLANSendText)
	m.HandleFunc("POST /api/lan/send-upload", s.handleLANSendUpload)
	m.HandleFunc("GET /api/lan/settings", s.handleLANGetSettings)
	m.HandleFunc("PUT /api/lan/settings", s.handleLANPutSettings)
	m.HandleFunc("GET /api/lan/requests", s.handleLANRequests)
	m.HandleFunc("POST /api/lan/requests/{id}/accept", s.handleLANAccept)
	m.HandleFunc("POST /api/lan/requests/{id}/reject", s.handleLANReject)

	// Admin
	m.HandleFunc("GET /api/admin/users", s.handleAdminListUsers)
	m.HandleFunc("POST /api/admin/users", s.handleAdminCreateUser)
	m.HandleFunc("PATCH /api/admin/users/{id}", s.handleAdminUpdateUser)
	m.HandleFunc("DELETE /api/admin/users/{id}", s.handleAdminDeleteUser)
	m.HandleFunc("GET /api/admin/mounts", s.handleAdminListMounts)
	m.HandleFunc("POST /api/admin/mounts", s.handleAdminSaveMount)
	m.HandleFunc("POST /api/admin/mounts/test", s.handleAdminTestMount)
	m.HandleFunc("POST /api/admin/mounts/{id}/cors", s.handleAdminMountCORS)
	m.HandleFunc("DELETE /api/admin/mounts/{id}", s.handleAdminDeleteMount)
	m.HandleFunc("GET /api/admin/acl", s.handleAdminListACL)
	m.HandleFunc("POST /api/admin/acl", s.handleAdminCreateACL)
	m.HandleFunc("DELETE /api/admin/acl/{id}", s.handleAdminDeleteACL)
	m.HandleFunc("GET /api/admin/settings", s.handleAdminGetSettings)
	m.HandleFunc("PUT /api/admin/settings", s.handleAdminPutSettings)
	m.HandleFunc("GET /api/admin/metrics", s.handleAdminMetrics)
	m.HandleFunc("GET /api/admin/audit", s.handleAdminAudit)

	// Protocols
	if s.davSrv != nil {
		m.Handle("/dav/", s.davSrv)
	}
	if s.mcpSrv != nil {
		m.Handle("/mcp", s.mcpSrv)
		m.Handle("/mcp/", s.mcpSrv)
	}

	// SPA Static Assets
	if s.assets != nil {
		m.Handle("/", s.assets)
	}
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Recovery
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("http panic recovered", "path", r.URL.Path, "err", rec, "stack", string(debug.Stack()))
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()

		// Global security headers
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")

		// CSRF protection for cookie-authenticated mutating /api requests
		if strings.HasPrefix(r.URL.Path, "/api/") &&
			!strings.HasPrefix(r.URL.Path, "/api/public/") &&
			!strings.HasPrefix(r.URL.Path, "/api/drop/") &&
			!strings.HasPrefix(r.URL.Path, "/api/uploads") &&
			r.URL.Path != "/api/auth/login" &&
			r.URL.Path != "/api/auth/setup" &&
			strings.TrimSpace(r.Header.Get("Authorization")) == "" {
			if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
				if !auth.VerifyCSRF(r) {
					writeError(w, http.StatusForbidden, "missing CSRF header (X-Cubby: 1)")
					return
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

// resolvePrincipal extracts authenticated user (Authorization header -> Session cookie -> Anonymous).
// When an Authorization header is present and fails authentication, it NEVER falls back to the session cookie.
func (s *Server) resolvePrincipal(r *http.Request) access.Principal {
	ip := auth.ClientIP(r)
	if hdr := strings.TrimSpace(r.Header.Get("Authorization")); hdr != "" {
		if len(hdr) >= 7 && strings.EqualFold(hdr[:7], "Bearer ") {
			tok := strings.TrimSpace(hdr[7:])
			if u, scopes, err := s.authSvc.ValidateAPIToken(r.Context(), tok); err == nil && u != nil {
				return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, Scopes: scopes, IP: ip}
			}
			return access.Principal{IP: ip, IsAnonymous: true}
		}
		if user, pass, ok := r.BasicAuth(); ok {
			if strings.HasPrefix(pass, "cby_") {
				if u, scopes, err := s.authSvc.ValidateAPIToken(r.Context(), pass); err == nil && u != nil {
					return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, Scopes: scopes, IP: ip}
				}
			}
			if ok, _ := s.authSvc.LoginLimiter.Allow(ip); !ok {
				return access.Principal{IP: ip, IsAnonymous: true}
			}
			if u, err := s.authSvc.AuthenticatePassword(r.Context(), user, pass); err == nil && u != nil {
				s.authSvc.LoginLimiter.RecordSuccess(ip)
				return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, IP: ip}
			}
			s.authSvc.LoginLimiter.RecordFailure(ip)
			return access.Principal{IP: ip, IsAnonymous: true}
		}
		// Any unrecognized/malformed Authorization header must NOT fall back to session cookie.
		return access.Principal{IP: ip, IsAnonymous: true}
	}
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if u, err := s.authSvc.ValidateSession(r.Context(), c.Value); err == nil && u != nil {
			return access.Principal{UserID: u.ID, Username: u.Username, Role: u.Role, IP: ip}
		}
	}
	return access.Principal{IP: ip, IsAnonymous: true}
}

func hasShareScope(p access.Principal) bool {
	return p.HasScope("shares") || p.HasScope("mcp")
}

func hasMemoScope(p access.Principal) bool {
	return p.HasScope("memos") || p.HasScope("mcp")
}

func shouldConsumeDownload(r *http.Request) bool {
	if r.Method == http.MethodHead {
		return false
	}
	rng := strings.TrimSpace(r.Header.Get("Range"))
	return rng == "" || strings.HasPrefix(rng, "bytes=0-")
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// uniqueSafeFilename caps the stem to <= 248 - len(ext) bytes (UTF-8 safe) and appends _<6hex>.
func uniqueSafeFilename(name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if len(ext) > 32 {
		ext = ""
		stem = name
	}
	maxStem := 248 - len(ext)
	if maxStem < 1 {
		maxStem = 1
	}
	stem = truncateUTF8Bytes(stem, maxStem)
	if stem == "" {
		stem = "file"
	}
	rnd := make([]byte, 3)
	_, _ = rand.Read(rnd)
	return fmt.Sprintf("%s_%s%s", stem, hex.EncodeToString(rnd), ext)
}

func (s *Server) requireUser(w http.ResponseWriter, r *http.Request) (access.Principal, bool) {
	p := s.resolvePrincipal(r)
	if p.IsAnonymous {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return p, false
	}
	return p, true
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (access.Principal, bool) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return p, false
	}
	if !p.IsAdmin() {
		writeError(w, http.StatusForbidden, "admin privileges required")
		return p, false
	}
	return p, true
}

// --- Safe Content Serving (Whitelist Inline + Sniffing Cross-Check + Sandbox CSP) ---

var safeInlineMIME = map[string]bool{
	"image/jpeg":      true,
	"image/png":       true,
	"image/gif":       true,
	"image/webp":      true,
	"image/avif":      true,
	"image/bmp":       true,
	"video/mp4":       true,
	"video/webm":      true,
	"video/ogg":       true,
	"video/quicktime": true,
	"audio/mpeg":      true,
	"audio/wav":       true,
	"audio/ogg":       true,
	"audio/opus":      true,
	"audio/flac":      true,
	"audio/mp4":       true,
	"audio/aac":       true,
	"application/pdf": true,
}

var dangerousExt = map[string]bool{
	".html": true, ".htm": true, ".xhtml": true, ".svg": true, ".svgz": true,
	".xml": true, ".xsl": true, ".js": true, ".mjs": true, ".swf": true,
}

// serveSafeContent serves an open ReadSeekCloser with strict MIME sniffing cross-checked against extension,
// forcing attachment for non-whitelisted / active formats (HTML/SVG/XML are NEVER served inline same-origin),
// and setting sandbox CSP on all user content responses.
func (s *Server) serveSafeContent(w http.ResponseWriter, r *http.Request, rc vfs.ReadSeekCloser, filename string, modTime time.Time, wantInline bool) {
	s.activeDownloads.Add(1)
	defer s.activeDownloads.Add(-1)

	// Sniff first 512 bytes then seek back to 0
	var sniff [512]byte
	n, _ := io.ReadFull(rc, sniff[:])
	_, _ = rc.Seek(0, io.SeekStart)

	sniffed := ""
	if n > 0 {
		sniffed = http.DetectContentType(sniff[:n])
		if semi := strings.IndexByte(sniffed, ';'); semi >= 0 {
			sniffed = strings.TrimSpace(sniffed[:semi])
		}
	}
	ext := strings.ToLower(path.Ext(filename))
	byExt := vfs.GuessMime(filename)

	finalMime := byExt
	if sniffed != "" && sniffed != "application/octet-stream" && sniffed != "text/plain" {
		// Prevent active content smuggling disguised as safe extension!
		if strings.Contains(sniffed, "html") || strings.Contains(sniffed, "svg") || strings.Contains(sniffed, "xml") {
			finalMime = "application/octet-stream"
		} else if byExt == "application/octet-stream" {
			finalMime = sniffed
		}
	}

	// Inline is ONLY permitted when BOTH extension is non-dangerous AND MIME is in the safe whitelist
	allowInline := wantInline && !dangerousExt[ext] && safeInlineMIME[finalMime]

	safeName := strings.ReplaceAll(path.Base(filename), `"`, `_`)
	if allowInline {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, safeName))
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'")
	} else {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
	w.Header().Set("Content-Type", finalMime)

	http.ServeContent(w, r, safeName, modTime, rc)
}

var directRawTextExt = map[string]bool{
	".txt": true, ".log": true, ".md": true, ".mdx": true, ".markdown": true,
	".json": true, ".jsonc": true, ".yaml": true, ".yml": true, ".toml": true,
	".ini": true, ".conf": true, ".cfg": true, ".env": true, ".properties": true,
	".xml": true, ".xsl": true, ".html": true, ".htm": true, ".xhtml": true, ".svg": true,
	".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".mts": true, ".jsx": true, ".tsx": true,
	".svelte": true, ".vue": true, ".css": true, ".scss": true, ".less": true,
	".go": true, ".rs": true, ".py": true, ".rb": true, ".php": true, ".java": true, ".kt": true,
	".c": true, ".h": true, ".cpp": true, ".hpp": true, ".cc": true, ".cs": true, ".swift": true,
	".sh": true, ".bash": true, ".zsh": true, ".fish": true, ".ps1": true, ".bat": true, ".cmd": true,
	".sql": true, ".graphql": true, ".gql": true, ".proto": true, ".dockerfile": true, ".makefile": true,
	".csv": true, ".tsv": true, ".diff": true, ".patch": true, ".gitignore": true, ".editorconfig": true,
}

var directRawTextNames = map[string]bool{
	"dockerfile": true, "makefile": true, "readme": true, "license": true, "changelog": true,
	"procfile": true, ".gitignore": true, ".gitattributes": true, ".env": true,
	".env.example": true, ".dockerignore": true, ".editorconfig": true,
}

// serveDirectRawContent serves a single shared file over /r/{token}[/{name}] safely:
//   - Text/code/scripts/configs (and HTML/SVG source!) -> text/plain or text/markdown (UTF-8) + inline + sandbox CSP (zero XSS, AI Agent / curl friendly)
//   - Safe images/videos/audios/PDF -> real MIME + inline + Range seeking + sandbox CSP (Markdown image/video/audio bed)
//   - Other binaries/archives -> real MIME + attachment + resumable downloads
func (s *Server) serveDirectRawContent(w http.ResponseWriter, r *http.Request, rc vfs.ReadSeekCloser, filename string, modTime time.Time, publicCORS bool, forceDownload bool) {
	s.activeDownloads.Add(1)
	defer s.activeDownloads.Add(-1)

	var sniff [512]byte
	n, _ := io.ReadFull(rc, sniff[:])
	_, _ = rc.Seek(0, io.SeekStart)

	sniffed := ""
	if n > 0 {
		sniffed = http.DetectContentType(sniff[:n])
		if semi := strings.IndexByte(sniffed, ';'); semi >= 0 {
			sniffed = strings.TrimSpace(sniffed[:semi])
		}
	}

	base := strings.ToLower(path.Base(filename))
	ext := strings.ToLower(path.Ext(base))
	safeName := strings.ReplaceAll(path.Base(filename), `"`, `_`)

	if publicCORS {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}

	// 1. Text / Code / Scripts / Markdown / HTML & SVG source -> ALWAYS safe plain/markdown text (never executable HTML/SVG!)
	isTextLike := directRawTextExt[ext] || directRawTextNames[base] || strings.HasPrefix(base, ".env.") ||
		(ext == "" && sniffed == "text/plain")
	if isTextLike {
		ct := "text/plain; charset=utf-8"
		if ext == ".md" || ext == ".markdown" || ext == ".mdx" {
			ct = "text/markdown; charset=utf-8"
		}
		disp := "inline"
		if forceDownload {
			disp = "attachment"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"`, disp, safeName))
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, safeName, modTime, rc)
		return
	}

	// 2. Safe media / PDF (strict extension + sniffing cross-check, full Range support)
	byExt := vfs.GuessMime(filename)
	switch ext {
	case ".m4v":
		byExt = "video/mp4"
	case ".m4a":
		byExt = "audio/mp4"
	case ".mov":
		byExt = "video/quicktime"
	case ".opus":
		byExt = "audio/opus"
	}
	finalMime := byExt
	if sniffed != "" && sniffed != "application/octet-stream" && sniffed != "text/plain" {
		if strings.Contains(sniffed, "html") || strings.Contains(sniffed, "svg") || strings.Contains(sniffed, "xml") {
			finalMime = "application/octet-stream"
		} else if byExt == "application/octet-stream" {
			finalMime = sniffed
		}
	}

	allowInline := !forceDownload && !dangerousExt[ext] && safeInlineMIME[finalMime]
	if allowInline {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, safeName))
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'")
	} else {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
	w.Header().Set("Content-Type", finalMime)
	http.ServeContent(w, r, safeName, modTime, rc)
}

// --- JSON & Error Helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		return
	case errors.Is(err, access.ErrUnauthenticated):
		writeError(w, http.StatusUnauthorized, "authentication required")
	case errors.Is(err, access.ErrForbidden), errors.Is(err, access.ErrReadOnly):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, access.ErrMountNotFound), errors.Is(err, access.ErrShareNotFound),
		errors.Is(err, share.ErrNotFound), errors.Is(err, memo.ErrNotFound), errors.Is(err, vfs.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, access.ErrShareExpired), errors.Is(err, share.ErrExpired):
		writeError(w, http.StatusGone, err.Error())
	case errors.Is(err, access.ErrShareLocked), errors.Is(err, share.ErrLocked):
		writeError(w, http.StatusForbidden, "password required")
	case errors.Is(err, share.ErrBadPassword):
		writeError(w, http.StatusUnauthorized, "invalid password")
	case errors.Is(err, share.ErrGuestDisabled):
		writeError(w, http.StatusForbidden, "guest upload is disabled")
	case errors.Is(err, share.ErrQuotaExceeded):
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, vfs.ErrInvalidPath), errors.Is(err, share.ErrInvalidSlug):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 2*1024*1024))
	return dec.Decode(dst)
}

// --- Auth Handlers ---

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if ok, banned := s.authSvc.LoginLimiter.Allow(ip); !ok {
		if banned {
			writeError(w, http.StatusTooManyRequests, "too many failed login attempts, temporarily locked")
			return
		}
		writeError(w, http.StatusTooManyRequests, "rate limited, please retry shortly")
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u, err := s.authSvc.AuthenticatePassword(r.Context(), body.Username, body.Password)
	if err != nil {
		s.authSvc.LoginLimiter.RecordFailure(ip)
		s.db.RecordAudit(r.Context(), nil, ip, "auth.login_failed", body.Username)
		writeError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	s.authSvc.LoginLimiter.RecordSuccess(ip)
	tok, exp, err := s.authSvc.CreateSession(r.Context(), u, ip, r.UserAgent())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create session failed")
		return
	}
	auth.SetSessionCookie(w, r, tok, exp)
	uid := u.ID
	s.db.RecordAudit(r.Context(), &uid, ip, "auth.login", u.Username)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		_ = s.authSvc.RevokeSession(r.Context(), c.Value)
	}
	auth.ClearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p := s.resolvePrincipal(r)
	var userObj any
	unread := 0
	if !p.IsAnonymous {
		u, _ := s.db.GetUserByID(r.Context(), p.UserID)
		userObj = u
		if s.shareSvc != nil {
			unread = s.shareSvc.UnreadInboxCount(r.Context(), p.UserID, p.IsAdmin())
		}
	}
	oidcInfo := map[string]any{"enabled": false}
	if s.oidcMgr != nil {
		oidcInfo = s.oidcMgr.PublicStatus(r.Context())
	}
	var guestPol share.GuestPolicy
	if s.shareSvc != nil {
		guestPol = s.shareSvc.GuestPolicy(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":           userObj,
		"needs_setup":    s.authSvc.NeedsSetup(r.Context()),
		"unread_inbox":   unread,
		"guest":          guestPol,
		"oidc":           oidcInfo,
		"version":        s.version,
		"preview_origin": s.cfg.PreviewOrigin,
		"public_url":     s.cfg.PublicURL,
	})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token    string `json:"token"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	u, err := s.authSvc.CompleteSetup(r.Context(), body.Token, body.Username, body.Password)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ip := auth.ClientIP(r)
	tok, exp, err := s.authSvc.CreateSession(r.Context(), u, ip, r.UserAgent())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session failed")
		return
	}
	auth.SetSessionCookie(w, r, tok, exp)
	uid := u.ID
	s.db.RecordAudit(r.Context(), &uid, ip, "auth.setup", u.Username)
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if s.oidcMgr == nil {
		writeError(w, http.StatusNotFound, "OIDC not configured")
		return
	}
	s.oidcMgr.HandleLogin(w, r)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if s.oidcMgr == nil {
		writeError(w, http.StatusNotFound, "OIDC not configured")
		return
	}
	s.oidcMgr.HandleCallback(w, r)
}
