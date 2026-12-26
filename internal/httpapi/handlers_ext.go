package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/fetchurl"
	"github.com/fipot/cubby/internal/imgbed"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/trash"
	"github.com/fipot/cubby/internal/versions"
	"github.com/fipot/cubby/internal/vfs"
	"github.com/fipot/cubby/internal/webdrop"
)

// --- Soft Trash Handlers ---

func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.trashSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "total": 0, "has_more": false})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 {
		limit = 50
	}
	items, total, hasMore, err := s.trashSvc.List(r.Context(), p, limit, offset)
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []trash.TrashItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"total":       total,
		"has_more":    hasMore,
		"next_offset": offset + len(items),
	})
}

func (s *Server) handleRestoreTrash(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.trashSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "trash service unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	mountID, restoredPath, err := s.trashSvc.Restore(r.Context(), p, id)
	if err != nil {
		if errors.Is(err, trash.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, err)
		return
	}
	if s.fileIndex != nil {
		if h, cleaned, ferr := s.guard.ForUser(r.Context(), p, mountID, restoredPath, access.PermRead); ferr == nil {
			if st, serr := h.Stat(r.Context(), cleaned); serr == nil {
				_ = s.fileIndex.UpsertPath(r.Context(), mountID, cleaned, st.Name, st.IsDir, st.Size, st.Mime, st.ModTime.Unix())
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mount_id": mountID, "path": restoredPath})
}

func (s *Server) handleDeleteTrash(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.trashSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "trash service unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.trashSvc.DeletePermanent(r.Context(), p, id); err != nil {
		if errors.Is(err, trash.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleEmptyTrash(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.trashSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": 0})
		return
	}
	n, err := s.trashSvc.Empty(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
}

// --- File & Memo Version History Handlers ---

func (s *Server) handleListFileVersions(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.verSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"versions": []any{}})
		return
	}
	q := r.URL.Query()
	list, err := s.verSvc.ListFileVersions(r.Context(), p, q.Get("mount"), q.Get("path"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if list == nil {
		list = []versions.FileVersionMeta{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": list})
}

func (s *Server) handleGetFileVersion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.verSvc == nil {
		writeError(w, http.StatusNotFound, "versions unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	v, err := s.verSvc.GetFileVersion(r.Context(), p, id)
	if err != nil {
		if errors.Is(err, versions.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleRestoreFileVersion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.verSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "versions unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	v, err := s.verSvc.RestoreFileVersion(r.Context(), p, id)
	if err != nil {
		if errors.Is(err, versions.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": v})
}

func (s *Server) handleListMemoVersions(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.verSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"versions": []any{}})
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if _, err := s.memoSvc.GetByID(r.Context(), p, id); err != nil {
		writeErr(w, err)
		return
	}
	list, err := s.verSvc.ListMemoVersions(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if list == nil {
		list = []versions.MemoVersion{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": list})
}

func (s *Server) handleRestoreMemoVersion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.verSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "versions unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid memo id")
		return
	}
	vid, err := strconv.ParseInt(r.PathValue("vid"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid version id")
		return
	}
	cur, err := s.memoSvc.GetByID(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := s.verSvc.GetMemoVersion(r.Context(), id, vid)
	if err != nil {
		if errors.Is(err, versions.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeErr(w, err)
		return
	}
	_ = s.verSvc.SnapshotMemo(r.Context(), id, cur.Content)
	content := v.Content
	updated, err := s.memoSvc.Update(r.Context(), p, id, memo.UpdateReq{Content: &content})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// --- Full-Disk FTS5 File Index Handlers ---

func (s *Server) handleIndexStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.fileIndex == nil {
		writeJSON(w, http.StatusOK, map[string]any{"total_entries": 0, "last_indexed": 0, "indexing": false})
		return
	}
	st, err := s.fileIndex.Stats(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTriggerReindex(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.fileIndex == nil {
		writeError(w, http.StatusServiceUnavailable, "file index unavailable")
		return
	}
	go func() {
		_, _ = s.fileIndex.ReindexAll(r.Context())
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": true})
}

// --- PicGo / ShareX / Typora One-Click Image Bed Handler ---

func (s *Server) handleUploadImage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.imgBedSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "image bed unavailable")
		return
	}
	if err := r.ParseMultipartForm(imgbed.MaxUploadBytes + (1 << 20)); err != nil {
		writeError(w, http.StatusBadRequest, "multipart form required")
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		file, hdr, err = r.FormFile("image")
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing multipart field 'file' or 'image'")
		return
	}
	defer file.Close()

	q := r.URL.Query()
	mountID := strings.TrimSpace(r.FormValue("mount_id"))
	if mountID == "" {
		mountID = strings.TrimSpace(q.Get("mount_id"))
	}
	dir := strings.TrimSpace(r.FormValue("dir"))
	if dir == "" {
		dir = strings.TrimSpace(q.Get("dir"))
	}
	stripEXIF := true
	if sv := strings.ToLower(strings.TrimSpace(r.FormValue("strip_exif"))); sv == "false" || sv == "0" {
		stripEXIF = false
	} else if qv := strings.ToLower(strings.TrimSpace(q.Get("strip_exif"))); qv == "false" || qv == "0" {
		stripEXIF = false
	}
	maxWidth, _ := strconv.Atoi(r.FormValue("max_width"))
	if maxWidth <= 0 {
		maxWidth, _ = strconv.Atoi(q.Get("max_width"))
	}
	quality, _ := strconv.Atoi(r.FormValue("quality"))
	if quality <= 0 {
		quality, _ = strconv.Atoi(q.Get("quality"))
	}

	res, err := s.imgBedSvc.Upload(r.Context(), p, imgbed.UploadReq{
		MountID:   mountID,
		Dir:       dir,
		Filename:  hdr.Filename,
		Reader:    file,
		StripEXIF: stripEXIF,
		MaxWidth:  maxWidth,
		Quality:   quality,
	})
	if err != nil {
		switch {
		case errors.Is(err, imgbed.ErrTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, err.Error())
		case errors.Is(err, imgbed.ErrUnsupportedFormat), errors.Is(err, imgbed.ErrEmptyImage), errors.Is(err, imgbed.ErrPixelBomb):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeErr(w, err)
		}
		return
	}

	// Build absolute URL for PicGo / ShareX / Typora compatibility
	base := s.resolveBaseURL(r)
	absURL := base + res.URL
	res.URL = absURL
	res.Markdown = fmt.Sprintf("![%s](%s)", res.Filename, absURL)

	if s.fileIndex != nil {
		_ = s.fileIndex.UpsertPath(r.Context(), res.MountID, res.Path, res.Filename, false, res.Size, vfs.GuessMime(res.Filename), time.Now().Unix())
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) resolveBaseURL(r *http.Request) string {
	if s.cfg != nil && strings.TrimSpace(s.cfg.PublicURL) != "" {
		return strings.TrimRight(strings.TrimSpace(s.cfg.PublicURL), "/")
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "localhost:8080"
	}
	return scheme + "://" + host
}

// --- URL Fetch Center & Quick Fetch Handlers ---

func writeFetchErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, fetchurl.ErrInvalidURL),
		errors.Is(err, fetchurl.ErrUnsafeAddress),
		errors.Is(err, fetchurl.ErrInvalidProxy),
		errors.Is(err, fetchurl.ErrInvalidSchedule),
		errors.Is(err, fetchurl.ErrInvalidCron),
		errors.Is(err, fetchurl.ErrInvalidRequest):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, fetchurl.ErrJobNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, fetchurl.ErrJobRunning):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeErr(w, err)
	}
}

func (s *Server) handleFetchURL(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "url fetch service unavailable")
		return
	}
	mountID := r.PathValue("m")
	var body struct {
		URL           string `json:"url"`
		Dir           string `json:"dir"`
		Filename      string `json:"filename"`
		DetectMode    string `json:"detect_mode"`
		MaxRetries    *int   `json:"max_retries"`
		RetryDelaySec *int   `json:"retry_delay_sec"`
		ProxyURL      string `json:"proxy_url"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.URL) == "" {
		writeError(w, http.StatusBadRequest, "url required")
		return
	}
	task, err := s.fetchSvc.StartWithOpts(r.Context(), p, fetchurl.CreateJobReq{
		URL:           body.URL,
		MountID:       mountID,
		Dir:           body.Dir,
		Filename:      body.Filename,
		Mode:          fetchurl.ModeOnce,
		DetectMode:    body.DetectMode,
		MaxRetries:    body.MaxRetries,
		RetryDelaySec: body.RetryDelaySec,
		ProxyURL:      body.ProxyURL,
	})
	if err != nil {
		writeFetchErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, task)
}

func (s *Server) handleListFetchTasks(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"tasks": []any{}})
		return
	}
	tasks := s.fetchSvc.List(p.UserID, p.IsAdmin())
	if tasks == nil {
		tasks = []fetchurl.Task{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleListFetchJobs(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []any{}, "total": 0, "has_more": false, "next_offset": 0})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 {
		limit = 50
	}
	jobs, total, hasMore, err := s.fetchSvc.ListJobs(r.Context(), p, fetchurl.ListJobsOpts{
		Mode:   q.Get("mode"),
		Query:  q.Get("q"),
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeFetchErr(w, err)
		return
	}
	if jobs == nil {
		jobs = []fetchurl.Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":        jobs,
		"total":       total,
		"has_more":    hasMore,
		"next_offset": offset + len(jobs),
	})
}

func (s *Server) handleCreateFetchJob(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "url fetch service unavailable")
		return
	}
	var req fetchurl.CreateJobReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	job, run, err := s.fetchSvc.CreateJob(r.Context(), p, req)
	if err != nil {
		writeFetchErr(w, err)
		return
	}
	resp := map[string]any{"job": job}
	if run != nil {
		resp["run"] = run
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleUpdateFetchJob(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "url fetch service unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req fetchurl.UpdateJobReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	job, err := s.fetchSvc.UpdateJob(r.Context(), p, id, req)
	if err != nil {
		writeFetchErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Server) handleDeleteFetchJob(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "url fetch service unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.fetchSvc.DeleteJob(r.Context(), p, id); err != nil {
		writeFetchErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRunFetchJob(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "url fetch service unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	run, err := s.fetchSvc.TriggerJob(r.Context(), p, id)
	if err != nil {
		writeFetchErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "run": run})
}

func (s *Server) handleListFetchRuns(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.fetchSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"runs": []any{}, "total": 0, "has_more": false, "next_offset": 0})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 {
		limit = 50
	}
	var jobIDPtr *int64
	if rawJID := strings.TrimSpace(q.Get("job_id")); rawJID != "" {
		if jid, err := strconv.ParseInt(rawJID, 10, 64); err == nil && jid > 0 {
			jobIDPtr = &jid
		}
	}
	runs, total, hasMore, err := s.fetchSvc.ListRuns(r.Context(), p, jobIDPtr, limit, offset)
	if err != nil {
		writeFetchErr(w, err)
		return
	}
	if runs == nil {
		runs = []fetchurl.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs":        runs,
		"total":       total,
		"has_more":    hasMore,
		"next_offset": offset + len(runs),
	})
}

// --- Zero-Install Browser LAN Transfer (/drop) Handlers ---

func (s *Server) handleDropEvents(w http.ResponseWriter, r *http.Request) {
	if s.webDropHub == nil {
		writeError(w, http.StatusServiceUnavailable, "web drop unavailable")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	q := r.URL.Query()
	room := q.Get("room")
	alias := q.Get("alias")
	device := q.Get("device")

	_, ch, leave, err := s.webDropHub.Join(room, alias, device, auth.ClientIP(r))
	if err != nil {
		if errors.Is(err, webdrop.ErrInvalidRoom) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	defer leave()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev.Data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, b)
			flusher.Flush()
		}
	}
}

func (s *Server) handleDropText(w http.ResponseWriter, r *http.Request) {
	if s.webDropHub == nil {
		writeError(w, http.StatusServiceUnavailable, "web drop unavailable")
		return
	}
	var body struct {
		FromID string `json:"from_id"`
		Secret string `json:"secret"`
		ToID   string `json:"to_id"`
		Text   string `json:"text"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := s.webDropHub.SendText(body.FromID, body.Secret, body.ToID, body.Text); err != nil {
		if errors.Is(err, webdrop.ErrUnauthorized) {
			writeError(w, http.StatusUnauthorized, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDropUpload(w http.ResponseWriter, r *http.Request) {
	if s.webDropHub == nil {
		writeError(w, http.StatusServiceUnavailable, "web drop unavailable")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart form required")
		return
	}
	var fromID, secret, toID string
	var offers []*webdrop.FileOffer

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if part.FileName() == "" {
			b, _ := io.ReadAll(io.LimitReader(part, 8192))
			switch part.FormName() {
			case "from_id":
				fromID = strings.TrimSpace(string(b))
			case "secret":
				secret = strings.TrimSpace(string(b))
			case "to_id":
				toID = strings.TrimSpace(string(b))
			}
			_ = part.Close()
			continue
		}
		offer, upErr := s.webDropHub.UploadFile(fromID, secret, toID, part.FileName(), part)
		_ = part.Close()
		if upErr != nil {
			if errors.Is(upErr, webdrop.ErrUnauthorized) {
				writeError(w, http.StatusUnauthorized, upErr.Error())
				return
			}
			if errors.Is(upErr, webdrop.ErrFileTooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, upErr.Error())
				return
			}
			writeError(w, http.StatusBadRequest, upErr.Error())
			return
		}
		offers = append(offers, offer)
	}
	if len(offers) == 0 {
		writeError(w, http.StatusBadRequest, "no files uploaded")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "offers": offers})
}

func (s *Server) handleDropDownload(w http.ResponseWriter, r *http.Request) {
	if s.webDropHub == nil {
		writeError(w, http.StatusServiceUnavailable, "web drop unavailable")
		return
	}
	id := r.PathValue("id")
	token := r.URL.Query().Get("token")
	fp, name, mime, _, ok := s.webDropHub.OpenFile(id, token)
	if !ok {
		writeError(w, http.StatusNotFound, "file expired or invalid token")
		return
	}
	f, err := os.Open(fp)
	if err != nil {
		writeError(w, http.StatusNotFound, "file unavailable")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusNotFound, "file unavailable")
		return
	}
	safeName := strings.ReplaceAll(path.Base(name), `"`, `_`)
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	http.ServeContent(w, r, safeName, st.ModTime(), f)
}
