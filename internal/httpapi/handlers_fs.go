package httpapi

import (
	"context"
	"errors"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/thumb"
	"github.com/fipot/cubby/internal/vfs"
	"github.com/fipot/cubby/internal/zipstream"
)

func (s *Server) handleListMounts(w http.ResponseWriter, r *http.Request) {
	p := s.resolvePrincipal(r)
	mounts, err := s.guard.ListMountsForUser(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	if mounts == nil {
		mounts = []access.MountInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"mounts": mounts})
}

func (s *Server) handleFSList(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	q := r.URL.Query()
	relPath := q.Get("path")
	cursor := q.Get("cursor")
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	p := s.resolvePrincipal(r)
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, relPath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	entries, next, err := h.List(r.Context(), cleaned, cursor, limit)
	if err != nil {
		writeErr(w, err)
		return
	}

	sortBy := strings.ToLower(q.Get("sort"))
	desc := strings.EqualFold(q.Get("order"), "desc")
	if sortBy != "" && sortBy != "name" {
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			var less bool
			switch sortBy {
			case "size":
				less = entries[i].Size < entries[j].Size
			case "mtime", "date", "mod_time":
				less = entries[i].ModTime.Before(entries[j].ModTime)
			case "type", "kind":
				less = strings.ToLower(path.Ext(entries[i].Name)) < strings.ToLower(path.Ext(entries[j].Name))
			default:
				less = strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
			}
			if desc {
				return !less
			}
			return less
		})
	} else if desc {
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			return strings.ToLower(entries[i].Name) > strings.ToLower(entries[j].Name)
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"mount":     mountID,
		"path":      cleaned,
		"entries":   entries,
		"next":      next,
		"read_only": h.ReadOnly(),
		"perm":      h.Perm(),
		"caps":      h.Caps(),
	})
}

func (s *Server) handleFSStat(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	relPath := r.URL.Query().Get("path")
	p := s.resolvePrincipal(r)
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, relPath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := h.Stat(r.Context(), cleaned)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleFSRaw(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	q := r.URL.Query()
	relPath := q.Get("path")
	wantInline := q.Get("inline") == "1" || q.Get("inline") == "true"
	wantDirect := q.Get("direct") != "0"

	p := s.resolvePrincipal(r)
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, relPath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := h.Stat(r.Context(), cleaned)
	if err != nil {
		writeErr(w, err)
		return
	}
	if st.IsDir {
		writeError(w, http.StatusBadRequest, "cannot download a directory directly; use /zip")
		return
	}
	if !p.IsAnonymous {
		s.db.TouchRecent(r.Context(), p.UserID, mountID, cleaned)
	}

	// If S3 direct presign is enabled and caller wants attachment download, redirect to presigned URL
	if wantDirect && !wantInline && h.Direct() && h.Caps().Presign {
		if u, err := h.PresignGet(r.Context(), cleaned, 15*time.Minute, st.Name); err == nil && u != "" {
			http.Redirect(w, r, u, http.StatusTemporaryRedirect)
			return
		}
	}

	rc, err := h.Open(r.Context(), cleaned)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()

	s.serveSafeContent(w, r, rc, st.Name, st.ModTime, wantInline)
}

func (s *Server) handleFSThumb(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	q := r.URL.Query()
	relPath := q.Get("path")
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 256
	}
	p := s.resolvePrincipal(r)
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, relPath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.thumbSvc.ServeHTTP(r.Context(), w, r, h, mountID, cleaned, size); err != nil {
		if errors.Is(err, thumb.ErrPixelBomb) {
			writeError(w, http.StatusUnprocessableEntity, "image dimensions exceed safety limit")
			return
		}
		if errors.Is(err, thumb.ErrUnsupported) {
			// Fallback to presigned/raw image for S3 or unsupported formats
			if h.Direct() && h.Caps().Presign {
				if u, perr := h.PresignGet(r.Context(), cleaned, 15*time.Minute, path.Base(cleaned)); perr == nil {
					http.Redirect(w, r, u, http.StatusTemporaryRedirect)
					return
				}
			}
			writeError(w, http.StatusNotFound, "thumbnail unavailable")
			return
		}
		writeErr(w, err)
	}
}

func (s *Server) handleFSSearch(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	q := r.URL.Query()
	kw := strings.ToLower(strings.TrimSpace(q.Get("q")))
	startPath := q.Get("path")
	p := s.resolvePrincipal(r)
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, startPath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kw == "" {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []vfs.Entry{}})
		return
	}
	if s.fileIndex != nil && cleaned == "" {
		if hits, ierr := s.fileIndex.Search(r.Context(), p, mountID, kw, 200); ierr == nil && len(hits) > 0 {
			entries := make([]vfs.Entry, 0, len(hits))
			for _, hit := range hits {
				entries = append(entries, vfs.Entry{
					Name:    hit.Name,
					Path:    hit.Path,
					IsDir:   hit.IsDir,
					Size:    hit.Size,
					Mime:    hit.Mime,
					ModTime: time.Unix(hit.ModTime, 0),
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{"mount": mountID, "query": kw, "entries": entries, "indexed": true})
			return
		}
	}
	results := searchMount(r.Context(), h, cleaned, kw, 200)
	writeJSON(w, http.StatusOK, map[string]any{"mount": mountID, "query": kw, "entries": results})
}

func searchMount(ctx context.Context, h *access.Handle, startDir, lowerKW string, maxResults int) []vfs.Entry {
	out := make([]vfs.Entry, 0, 16)
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > 6 || len(out) >= maxResults || ctx.Err() != nil {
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

func (s *Server) handleFSZip(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	paths := r.URL.Query()["path"]
	if len(paths) == 0 {
		paths = []string{""}
	}
	p := s.resolvePrincipal(r)
	// Verify every requested path through Guard before starting stream!
	var h *access.Handle
	cleaned := make([]string, 0, len(paths))
	for _, raw := range paths {
		hh, cp, err := s.guard.ForUser(r.Context(), p, mountID, raw, access.PermRead)
		if err != nil {
			writeErr(w, err)
			return
		}
		h = hh
		cleaned = append(cleaned, cp)
	}
	dlName := r.URL.Query().Get("name")
	if dlName == "" {
		if len(cleaned) == 1 && cleaned[0] != "" {
			dlName = path.Base(cleaned[0]) + ".zip"
		} else {
			dlName = mountID + ".zip"
		}
	}
	s.activeDownloads.Add(1)
	defer s.activeDownloads.Add(-1)
	_ = zipstream.StreamPaths(r.Context(), w, h, cleaned, dlName)
}

func (s *Server) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	p := s.resolvePrincipal(r)
	var body struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, body.Path, access.PermWrite)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Mkdir(r.Context(), cleaned); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "path": cleaned})
}

func (s *Server) handleFSMove(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	p := s.resolvePrincipal(r)
	var body struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	h, src, err := s.guard.ForUser(r.Context(), p, mountID, body.From, access.PermWrite|access.PermDelete)
	if err != nil {
		writeErr(w, err)
		return
	}
	_, dst, err := s.guard.ForUser(r.Context(), p, mountID, body.To, access.PermWrite)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Rename(r.Context(), src, dst); err != nil {
		writeErr(w, err)
		return
	}
	if s.fileIndex != nil {
		_ = s.fileIndex.DeletePath(r.Context(), mountID, src)
		if st, serr := h.Stat(r.Context(), dst); serr == nil {
			_ = s.fileIndex.UpsertPath(r.Context(), mountID, dst, st.Name, st.IsDir, st.Size, st.Mime, st.ModTime.Unix())
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "from": src, "to": dst})
}

func (s *Server) handleFSCopy(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	p := s.resolvePrincipal(r)
	var body struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	src, err := vfs.CleanRel(body.From)
	if err != nil {
		writeErr(w, err)
		return
	}
	dst, err := vfs.CleanRel(body.To)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.guard.Copy(r.Context(), p, mountID, src, dst); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "from": src, "to": dst})
}

func (s *Server) handleFSDelete(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	p := s.resolvePrincipal(r)
	var body struct {
		Path      string   `json:"path"`
		Paths     []string `json:"paths"`
		Permanent bool     `json:"permanent"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	targets := body.Paths
	if len(targets) == 0 && body.Path != "" {
		targets = []string{body.Path}
	}
	if len(targets) == 0 {
		writeError(w, http.StatusBadRequest, "no paths provided")
		return
	}
	useTrash := !body.Permanent && s.trashSvc != nil && !p.IsAnonymous
	for _, raw := range targets {
		if useTrash {
			if _, err := s.trashSvc.MoveToTrash(r.Context(), p, mountID, raw); err != nil {
				writeErr(w, err)
				return
			}
			if s.fileIndex != nil {
				if cleaned, cerr := vfs.CleanRel(raw); cerr == nil && cleaned != "" {
					_ = s.fileIndex.DeletePath(r.Context(), mountID, cleaned)
				}
			}
			continue
		}
		h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, raw, access.PermDelete)
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := h.Remove(r.Context(), cleaned, true); err != nil {
			writeErr(w, err)
			return
		}
		if s.fileIndex != nil && cleaned != "" {
			_ = s.fileIndex.DeletePath(r.Context(), mountID, cleaned)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": len(targets), "trashed": useTrash})
}

func (s *Server) handleFSPresign(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	p := s.resolvePrincipal(r)
	var body struct {
		Action   string              `json:"action"` // init | complete | abort
		Path     string              `json:"path"`
		Size     int64               `json:"size"`
		UploadID string              `json:"upload_id"`
		Parts    []vfs.CompletedPart `json:"parts"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, body.Path, access.PermWrite)
	if err != nil {
		writeErr(w, err)
		return
	}
	switch body.Action {
	case "", "init":
		plan, err := h.PresignMultipart(r.Context(), cleaned, body.Size)
		if err != nil {
			writeError(w, http.StatusNotImplemented, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, plan)
	case "complete":
		if err := h.CompleteMultipart(r.Context(), cleaned, body.UploadID, body.Parts); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "abort":
		_ = h.AbortMultipart(r.Context(), cleaned, body.UploadID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeError(w, http.StatusBadRequest, "unknown presign action")
	}
}

func (s *Server) handleFSPutFile(w http.ResponseWriter, r *http.Request) {
	mountID := r.PathValue("m")
	relPath := r.URL.Query().Get("path")
	p := s.resolvePrincipal(r)
	h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, relPath, access.PermWrite)
	if err != nil {
		writeErr(w, err)
		return
	}
	if s.verSvc != nil {
		_ = s.verSvc.SnapshotExistingFile(r.Context(), p, mountID, cleaned)
	}
	wc, err := h.Create(r.Context(), cleaned, r.ContentLength)
	if err != nil {
		writeErr(w, err)
		return
	}
	if s.tusSvc != nil {
		s.tusSvc.ActiveTransfers.Add(1)
		defer s.tusSvc.ActiveTransfers.Add(-1)
	}

	written, copyErr := vfs.CopyBuffered(wc, r.Body)
	closeErr := wc.Close()
	if copyErr != nil {
		writeErr(w, copyErr)
		return
	}
	if closeErr != nil {
		writeErr(w, closeErr)
		return
	}
	if s.verSvc != nil {
		_ = s.verSvc.SnapshotExistingFile(r.Context(), p, mountID, cleaned)
	}
	if s.fileIndex != nil {
		_ = s.fileIndex.UpsertPath(r.Context(), mountID, cleaned, path.Base(cleaned), false, written, vfs.GuessMime(cleaned), time.Now().Unix())
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": cleaned, "size": written})
}

// --- tus 1.0 Handlers ---

func (s *Server) handleTusOptions(w http.ResponseWriter, r *http.Request) {
	s.tusSvc.HandleOptions(w, r)
}
func (s *Server) handleTusCreate(w http.ResponseWriter, r *http.Request) {
	s.tusSvc.HandleCreate(w, r, s.resolvePrincipal(r))
}
func (s *Server) handleTusHead(w http.ResponseWriter, r *http.Request) {
	s.tusSvc.HandleHead(w, r, r.PathValue("id"))
}
func (s *Server) handleTusPatch(w http.ResponseWriter, r *http.Request) {
	s.tusSvc.HandlePatch(w, r, r.PathValue("id"))
}
func (s *Server) handleTusDelete(w http.ResponseWriter, r *http.Request) {
	s.tusSvc.HandleDelete(w, r, r.PathValue("id"))
}

// --- Personal (Stars / Recents / API Tokens) ---

func (s *Server) handleListStars(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	items, err := s.db.ListStars(r.Context(), p.UserID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []store.StarItem{}
	}
	groups, err := s.db.ListStarGroups(r.Context(), p.UserID)
	if err != nil {
		groups = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"stars": items, "groups": groups})
}

func (s *Server) handleAddStar(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		MountID   string `json:"mount_id"`
		Path      string `json:"path"`
		GroupName string `json:"group_name"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	_, cleaned, err := s.guard.ForUser(r.Context(), p, body.MountID, body.Path, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.db.AddStar(r.Context(), p.UserID, body.MountID, cleaned, body.GroupName); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMoveStar(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		MountID   string `json:"mount_id"`
		Path      string `json:"path"`
		GroupName string `json:"group_name"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	cleaned, err := vfs.CleanRel(body.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.db.UpdateStarGroup(r.Context(), p.UserID, body.MountID, cleaned, body.GroupName); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRemoveStar(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		MountID string `json:"mount_id"`
		Path    string `json:"path"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	cleaned, err := vfs.CleanRel(body.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.db.RemoveStar(r.Context(), p.UserID, body.MountID, cleaned); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCreateStarGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Name) == "" {
		writeError(w, http.StatusBadRequest, "分组名称不能为空")
		return
	}
	if err := s.db.CreateStarGroup(r.Context(), p.UserID, body.Name); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (s *Server) handleRenameStarGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.From) == "" || strings.TrimSpace(body.To) == "" {
		writeError(w, http.StatusBadRequest, "分组名称不能为空")
		return
	}
	if err := s.db.RenameStarGroup(r.Context(), p.UserID, body.From, body.To); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteStarGroup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Name) == "" {
		writeError(w, http.StatusBadRequest, "分组名称不能为空")
		return
	}
	if err := s.db.DeleteStarGroup(r.Context(), p.UserID, body.Name); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListRecents(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	items, err := s.db.ListRecents(r.Context(), p.UserID, 50)
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []store.RecentItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"recents": items})
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	tokens, err := s.db.ListAPITokens(r.Context(), p.UserID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if tokens == nil {
		tokens = []store.APIToken{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

var allowedTokenScopes = map[string]bool{
	"files:read":  true,
	"files:write": true,
	"shares":      true,
	"memos":       true,
	"mcp":         true,
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if len(p.Scopes) > 0 {
		writeError(w, http.StatusForbidden, "API tokens cannot create other API tokens")
		return
	}
	var body struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	var scopes []string
	if len(body.Scopes) == 0 {
		scopes = []string{"files:read", "files:write", "shares", "memos", "mcp"}
	} else {
		seen := make(map[string]bool, len(body.Scopes))
		for _, raw := range body.Scopes {
			sc := strings.TrimSpace(raw)
			if !allowedTokenScopes[sc] {
				writeError(w, http.StatusBadRequest, "invalid scope: "+sc)
				return
			}
			if !seen[sc] {
				seen[sc] = true
				scopes = append(scopes, sc)
			}
		}
	}
	plain, rec, err := s.authSvc.CreateAPIToken(r.Context(), p.UserID, body.Name, scopes)
	if err != nil {
		writeErr(w, err)
		return
	}
	uid := p.UserID
	s.db.RecordAudit(r.Context(), &uid, p.IP, "token.create", body.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"token": plain, "record": rec})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if len(p.Scopes) > 0 {
		writeError(w, http.StatusForbidden, "API tokens cannot delete API tokens")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.db.DeleteAPIToken(r.Context(), id, p.UserID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
