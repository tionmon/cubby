package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/fipot/cubby/internal/localsend"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/vfs"
)

// --- Memos ---

func (s *Server) handleListMemos(w http.ResponseWriter, r *http.Request) {
	p := s.resolvePrincipal(r)
	q := r.URL.Query()
	cursor, _ := strconv.ParseInt(q.Get("cursor"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	archived := q.Get("archived") == "1" || q.Get("archived") == "true"

	list, next, err := s.memoSvc.List(r.Context(), p, memo.ListOpts{
		Query:      q.Get("q"),
		Tag:        q.Get("tag"),
		Visibility: q.Get("visibility"),
		Archived:   archived,
		Cursor:     cursor,
		Limit:      limit,
		Date:       q.Get("date"),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memos": list, "next_cursor": next})
}

func (s *Server) handleCreateMemo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var req memo.CreateReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	m, err := s.memoSvc.Create(r.Context(), p, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	if s.verSvc != nil {
		_ = s.verSvc.SnapshotMemo(r.Context(), m.ID, m.Content)
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handleUpdateMemo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req memo.UpdateReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if s.verSvc != nil && req.Content != nil {
		if prev, perr := s.memoSvc.GetByID(r.Context(), p, id); perr == nil {
			_ = s.verSvc.SnapshotMemo(r.Context(), id, prev.Content)
		}
	}
	m, err := s.memoSvc.Update(r.Context(), p, id, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	if s.verSvc != nil && req.Content != nil {
		_ = s.verSvc.SnapshotMemo(r.Context(), m.ID, m.Content)
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleDeleteMemo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.memoSvc.Delete(r.Context(), p, id); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleShareMemo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		ExpireSeconds int64 `json:"expire_seconds"`
		MaxDownloads  int64 `json:"max_downloads"`
	}
	_ = decodeJSON(r, &body)
	sh, err := s.memoSvc.ShareAsCode(r.Context(), p, id, s.shareSvc, body.ExpireSeconds, body.MaxDownloads)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) handleMemoUpload(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasMemoScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: memos")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart form required")
		return
	}
	sub := fmt.Sprintf("memos/%d", p.UserID)
	h, err := s.guard.ForManaged(r.Context(), sub, access.PermAll)
	if err != nil {
		writeErr(w, err)
		return
	}
	var uploaded []memo.Attachment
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
			_ = part.Close()
			continue
		}
		base := path.Base(strings.ReplaceAll(part.FileName(), `\`, "/"))
		cleanName, cerr := vfs.CleanRel(base)
		if cerr != nil || cleanName == "" {
			cleanName = "attachment.bin"
		}
		saveName := uniqueSafeFilename(cleanName)

		wc, err := h.Create(r.Context(), saveName, -1)
		if err != nil {
			_ = part.Close()
			writeErr(w, err)
			return
		}
		written, copyErr := vfs.CopyBuffered(wc, part)
		closeErr := wc.Close()
		_ = part.Close()
		if copyErr != nil || closeErr != nil {
			_ = h.Remove(r.Context(), saveName, false)
			writeError(w, http.StatusInternalServerError, "upload failed")
			return
		}
		uploaded = append(uploaded, memo.Attachment{
			MountID: access.ManagedMountID,
			Path:    sub + "/" + saveName,
			Name:    cleanName,
			Size:    written,
			Mime:    vfs.GuessMime(cleanName),
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{"attachments": uploaded})
}

func (s *Server) handleMemoAttachment(w http.ResponseWriter, r *http.Request) {
	p := s.resolvePrincipal(r)
	attID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var memoID int64
	var att memo.Attachment
	err = s.db.Read.QueryRowContext(r.Context(),
		"SELECT memo_id, id, mount_id, path, name, size, mime FROM memo_attachments WHERE id = ?",
		attID,
	).Scan(&memoID, &att.ID, &att.MountID, &att.Path, &att.Name, &att.Size, &att.Mime)
	if err != nil {
		writeError(w, http.StatusNotFound, "attachment not found")
		return
	}
	// Verify caller can view the parent memo!
	if _, err := s.memoSvc.GetByID(r.Context(), p, memoID); err != nil {
		writeErr(w, err)
		return
	}
	wantInline := r.URL.Query().Get("inline") == "1"
	s.serveAttachment(w, r, p, att, wantInline)
}

func (s *Server) serveAttachment(w http.ResponseWriter, r *http.Request, p access.Principal, att memo.Attachment, wantInline bool) {
	var (
		h   *access.Handle
		rel string
		err error
	)
	if att.MountID == access.ManagedMountID {
		h, err = s.guard.ForManaged(r.Context(), "", access.PermRead)
		rel = att.Path
	} else {
		h, rel, err = s.guard.ForUser(r.Context(), p, att.MountID, att.Path, access.PermRead)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := h.Stat(r.Context(), rel)
	if err != nil {
		writeErr(w, err)
		return
	}
	rc, err := h.Open(r.Context(), rel)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()
	s.serveSafeContent(w, r, rc, att.Name, st.ModTime, wantInline)
}

func (s *Server) handleMemoTags(w http.ResponseWriter, r *http.Request) {
	p := s.resolvePrincipal(r)
	tags, err := s.memoSvc.ListTags(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	heatmap, err := s.memoSvc.ActivityHeatmap(r.Context(), p, 112)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags, "heatmap": heatmap})
}

// --- Unified Command Palette Global Search ---

func (s *Server) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	kw := strings.TrimSpace(r.URL.Query().Get("q"))
	mountID := r.URL.Query().Get("mount")
	dir := r.URL.Query().Get("path")
	if kw == "" {
		writeJSON(w, http.StatusOK, map[string]any{"memos": []any{}, "shares": []any{}, "files": []any{}})
		return
	}

	memos, _, _ := s.memoSvc.List(r.Context(), p, memo.ListOpts{Query: kw, Limit: 10})
	if memos == nil {
		memos = []memo.Memo{}
	}
	lower := strings.ToLower(kw)
	var matchedShares []any
	if hasShareScope(p) {
		allShares, _ := s.shareSvc.ListShares(r.Context(), p.UserID, p.IsAdmin())
		for _, sh := range allShares {
			if strings.Contains(strings.ToLower(sh.Title), lower) ||
				strings.Contains(strings.ToLower(sh.Code), lower) ||
				strings.Contains(strings.ToLower(sh.Slug), lower) {
				matchedShares = append(matchedShares, sh)
				if len(matchedShares) >= 10 {
					break
				}
			}
		}
	}

	var files []vfs.Entry
	usedIndex := false
	if s.fileIndex != nil && dir == "" {
		if hits, ierr := s.fileIndex.Search(r.Context(), p, mountID, kw, 20); ierr == nil && len(hits) > 0 {
			usedIndex = true
			for _, hit := range hits {
				pPath := hit.Path
				if mountID == "" {
					pPath = hit.MountID + ":" + hit.Path
				}
				files = append(files, vfs.Entry{
					Name:    hit.Name,
					Path:    pPath,
					IsDir:   hit.IsDir,
					Size:    hit.Size,
					Mime:    hit.Mime,
					ModTime: time.Unix(hit.ModTime, 0),
				})
			}
		}
	}
	if !usedIndex {
		if mountID != "" {
			if h, cleaned, err := s.guard.ForUser(r.Context(), p, mountID, dir, access.PermRead); err == nil {
				files = searchMount(r.Context(), h, cleaned, lower, 20)
			}
		} else {
			mounts, _ := s.guard.ListMountsForUser(r.Context(), p)
			for _, m := range mounts {
				if h, _, err := s.guard.ForUser(r.Context(), p, m.ID, "", access.PermRead); err == nil {
					found := searchMount(r.Context(), h, "", lower, 10)
					for i := range found {
						found[i].Path = m.ID + ":" + found[i].Path
					}
					files = append(files, found...)
				}
				if len(files) >= 20 {
					break
				}
			}
		}
	}
	if matchedShares == nil {
		matchedShares = []any{}
	}
	if files == nil {
		files = []vfs.Entry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":  kw,
		"memos":  memos,
		"shares": matchedShares,
		"files":  files,
	})
}

// --- LAN / LocalSend Handlers ---

func (s *Server) handleLANDevices(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"devices": []any{}, "pending": []any{}, "running": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices":     s.lanSvc.ListPeers(),
		"pending":     s.lanSvc.ListPending(),
		"fingerprint": s.lanSvc.Fingerprint(),
		"settings":    s.lanSvc.Settings(),
		"running":     s.lanSvc.IsRunning(),
		"multicast":   s.lanSvc.MulticastActive(),
		"lan_ips":     s.lanSvc.LANIPs(),
	})
}

func (s *Server) handleLANDeletePeer(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend unavailable")
		return
	}
	s.lanSvc.RemovePeer(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLANScan(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend unavailable")
		return
	}
	s.lanSvc.ScanNow(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"devices": s.lanSvc.ListPeers(),
	})
}

func (s *Server) handleLANSendText(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend unavailable")
		return
	}
	var body struct {
		PeerID string `json:"peer_id"`
		Text   string `json:"text"`
		PIN    string `json:"pin"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := s.lanSvc.SendText(r.Context(), body.PeerID, body.Text, body.PIN); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLANSendUpload(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend unavailable")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart form required")
		return
	}
	var peerID, pin string
	var files []localsend.DirectSendFile
	defer func() {
		for _, f := range files {
			_ = os.Remove(f.TmpPath)
		}
	}()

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
			case "peer_id":
				peerID = strings.TrimSpace(string(b))
			case "pin":
				pin = strings.TrimSpace(string(b))
			}
			_ = part.Close()
			continue
		}
		tf, err := os.CreateTemp(s.cfg.UploadsDir(), "lan-send-*")
		if err != nil {
			_ = part.Close()
			writeError(w, http.StatusInternalServerError, "temp file error")
			return
		}
		hsh := sha256.New()
		n, copyErr := vfs.CopyBuffered(tf, io.TeeReader(part, hsh))
		_ = tf.Close()
		_ = part.Close()
		if copyErr != nil {
			_ = os.Remove(tf.Name())
			writeError(w, http.StatusInternalServerError, "read upload failed")
			return
		}
		files = append(files, localsend.DirectSendFile{
			Name:    localsend.SanitizeFileName(part.FileName()),
			TmpPath: tf.Name(),
			Size:    n,
			SHA256:  hex.EncodeToString(hsh.Sum(nil)),
		})
	}
	if peerID == "" || len(files) == 0 {
		writeError(w, http.StatusBadRequest, "请选择目标设备和文件")
		return
	}
	if err := s.lanSvc.SendDirectFiles(r.Context(), peerID, pin, files); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLANAddPeer(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend service unavailable")
		return
	}
	var body struct {
		IP   string `json:"ip"`
		Port int    `json:"port"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.IP) == "" {
		writeError(w, http.StatusBadRequest, "ip required")
		return
	}
	peer, err := s.lanSvc.RegisterPeer(r.Context(), strings.TrimSpace(body.IP), body.Port)
	if err != nil {
		writeError(w, http.StatusBadGateway, "无法连接设备: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, peer)
}

func (s *Server) handleLANEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend unavailable")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.lanSvc.Subscribe()
	defer unsub()

	// Push initial state immediately
	initPayload, _ := json.Marshal(map[string]any{
		"devices": s.lanSvc.ListPeers(),
		"pending": s.lanSvc.ListPending(),
	})
	fmt.Fprintf(w, "event: init\ndata: %s\n\n", initPayload)
	flusher.Flush()

	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			b, _ := json.Marshal(ev.Data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, b)
			flusher.Flush()
		}
	}
}

func (s *Server) handleLANSend(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend unavailable")
		return
	}
	var body struct {
		PeerID  string   `json:"peer_id"`
		MountID string   `json:"mount_id"`
		Paths   []string `json:"paths"`
		PIN     string   `json:"pin"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := s.lanSvc.SendFiles(r.Context(), p, body.PeerID, body.MountID, body.Paths, body.PIN); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLANGetSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeJSON(w, http.StatusOK, localsend.Settings{})
		return
	}
	writeJSON(w, http.StatusOK, s.lanSvc.Settings())
}

func (s *Server) handleLANPutSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeError(w, http.StatusServiceUnavailable, "LocalSend unavailable")
		return
	}
	var st localsend.Settings
	if err := decodeJSON(r, &st); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := s.lanSvc.UpdateSettings(r.Context(), st); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.lanSvc.Settings())
}

func (s *Server) handleLANRequests(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	if s.lanSvc == nil {
		writeJSON(w, http.StatusOK, map[string]any{"requests": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": s.lanSvc.ListPending()})
}

func (s *Server) handleLANAccept(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.lanSvc == nil || !s.lanSvc.RespondRequest(r.PathValue("id"), true) {
		writeError(w, http.StatusNotFound, "request expired or not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLANReject(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.lanSvc == nil || !s.lanSvc.RespondRequest(r.PathValue("id"), false) {
		writeError(w, http.StatusNotFound, "request expired or not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
