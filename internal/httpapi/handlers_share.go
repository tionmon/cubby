package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/memo"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/vfs"
	"github.com/fipot/cubby/internal/zipstream"
)

func (s *Server) handleListShares(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 {
		limit = 50
	}
	list, total, hasMore, err := s.shareSvc.ListSharesPaged(r.Context(), p.UserID, p.IsAdmin(), share.ListSharesOpts{
		Kind:   q.Get("kind"),
		Query:  q.Get("q"),
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if list == nil {
		list = []share.Share{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"shares":      list,
		"total":       total,
		"has_more":    hasMore,
		"next_offset": offset + len(list),
	})
}

func (s *Server) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	var req share.CreateReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	sh, err := s.shareSvc.Create(r.Context(), p, req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) handleEnsureDirectShare(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	var body struct {
		MountID string `json:"mount_id"`
		Path    string `json:"path"`
	}
	if err := decodeJSON(r, &body); err != nil || body.MountID == "" || body.Path == "" {
		writeError(w, http.StatusBadRequest, "mount_id and path required")
		return
	}
	sh, err := s.shareSvc.EnsureDirectLink(r.Context(), p, body.MountID, body.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	token := sh.ID
	if sh.Slug != "" {
		token = sh.Slug
	}
	filename := sh.Title
	if len(sh.Items) == 1 && sh.Items[0].Name != "" {
		filename = sh.Items[0].Name
	}
	rawPath := "/r/" + url.PathEscape(token)
	if sh.Slug == "" || !strings.Contains(sh.Slug, ".") {
		rawPath += "/" + url.PathEscape(filename)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"share":    sh,
		"token":    token,
		"filename": filename,
		"raw_url":  rawPath,
	})
}

func (s *Server) handleUpdateShare(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	var body struct {
		Title        *string `json:"title"`
		Slug         *string `json:"slug"`
		Revoked      *bool   `json:"revoked"`
		MaxDownloads *int64  `json:"max_downloads"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := s.shareSvc.UpdateShare(r.Context(), r.PathValue("id"), p.UserID, p.IsAdmin(), body.Title, body.Slug, body.Revoked, body.MaxDownloads); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteShare(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	if err := s.shareSvc.DeleteShare(r.Context(), r.PathValue("id"), p.UserID, p.IsAdmin()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleShareDirectUpload(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	shareID := r.PathValue("id")
	if err := s.shareSvc.CheckOwner(r.Context(), shareID, p.UserID, p.IsAdmin()); err != nil {
		writeErr(w, err)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart form required")
		return
	}
	var items []share.ShareItem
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
		item, err := s.shareSvc.AddManagedFile(r.Context(), shareID, part.FileName(), -1, part)
		_ = part.Close()
		if err != nil {
			writeErr(w, err)
			return
		}
		items = append(items, *item)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"items": items})
}

// --- Unified Inbox ---

func (s *Server) handleListInbox(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 {
		limit = 50
	}
	items, total, hasMore, err := s.shareSvc.ListInboxPaged(r.Context(), p.UserID, p.IsAdmin(), share.ListInboxOpts{
		Source: q.Get("source"),
		Query:  q.Get("q"),
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []share.InboxItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"unread":      s.shareSvc.UnreadInboxCount(r.Context(), p.UserID, p.IsAdmin()),
		"total":       total,
		"has_more":    hasMore,
		"next_offset": offset + len(items),
	})
}

func (s *Server) handleMarkInboxRead(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.shareSvc.MarkInboxRead(r.Context(), id, p.UserID, p.IsAdmin()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteInbox(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.shareSvc.DeleteInboxItem(r.Context(), id, p.UserID, p.IsAdmin()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleArchiveInbox(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) {
		writeError(w, http.StatusForbidden, "missing required scope: shares")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var body struct {
		MountID string `json:"mount_id"`
		Dir     string `json:"dir"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.MountID == "" {
		writeError(w, http.StatusBadRequest, "mount_id required")
		return
	}
	dstPath, err := s.shareSvc.ArchiveInboxItem(r.Context(), p, id, body.MountID, body.Dir)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mount_id": body.MountID, "path": dstPath})
}

func (s *Server) handleAttachInbox(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !hasShareScope(p) || !hasMemoScope(p) {
		writeError(w, http.StatusForbidden, "missing required scopes: shares and memos")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	it, err := s.shareSvc.GetInboxItem(r.Context(), id, p.UserID, p.IsAdmin())
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		MemoID     int64  `json:"memo_id"`
		Content    string `json:"content"`
		Visibility string `json:"visibility"`
	}
	_ = decodeJSON(r, &body)

	att := memo.Attachment{
		MountID: it.MountID,
		Path:    it.Path,
		Name:    it.Name,
		Size:    it.Size,
		Mime:    it.Mime,
	}
	if body.MemoID > 0 {
		added, err := s.memoSvc.AddAttachment(r.Context(), p, body.MemoID, att)
		if err != nil {
			writeErr(w, err)
			return
		}
		_ = s.shareSvc.MarkInboxRead(r.Context(), id, p.UserID, p.IsAdmin())
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "memo_id": body.MemoID, "attachment": added})
		return
	}
	content := strings.TrimSpace(body.Content)
	if content == "" {
		content = fmt.Sprintf("来自收件箱（%s）：%s #收件箱", it.Source, it.Name)
		if it.Note != "" {
			content += "\n" + it.Note
		}
	}
	m, err := s.memoSvc.CreateWithTrustedAttachments(r.Context(), p, memo.CreateReq{
		Content:     content,
		Visibility:  body.Visibility,
		Attachments: []memo.Attachment{att},
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	_ = s.shareSvc.MarkInboxRead(r.Context(), id, p.UserID, p.IsAdmin())
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "memo": m})
}

// --- Public Share / Pickup / Dropzone / Guest Send ---

func (s *Server) unlockCookieFor(r *http.Request, token string) string {
	// Check cookie by token directly, or find share ID and check its cookie
	if c, err := r.Cookie(auth.ShareUnlockCookieName(token)); err == nil && c.Value != "" {
		return c.Value
	}
	// Try matching any cubby_unlock_* cookie whose HMAC verifies the share ID
	var id string
	norm := share.NormalizeCode(token)
	if err := s.db.Read.QueryRowContext(r.Context(),
		"SELECT id FROM shares WHERE id = ? OR slug = ? OR code = ? LIMIT 1",
		token, token, norm,
	).Scan(&id); err == nil && id != "" {
		if c, err := r.Cookie(auth.ShareUnlockCookieName(id)); err == nil && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

func (s *Server) handlePublicPickup(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if ok, banned := s.authSvc.PickupLimiter.Allow(ip); !ok {
		if banned {
			writeError(w, http.StatusTooManyRequests, "尝试次数过多，IP 已临时封禁 1 小时")
			return
		}
		writeError(w, http.StatusTooManyRequests, "请求过于频繁，请稍后再试")
		return
	}

	var body struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	norm := share.NormalizeCode(body.Code)
	if len(norm) < 4 || len(norm) > 12 {
		s.authSvc.PickupLimiter.RecordFailure(ip)
		writeError(w, http.StatusNotFound, "取件码无效或已过期")
		return
	}

	sh, err := s.shareSvc.LookupPublic(r.Context(), norm, s.unlockCookieFor(r, norm))
	if err != nil {
		s.authSvc.PickupLimiter.RecordFailure(ip)
		writeErr(w, err)
		return
	}
	if sh.Kind != "code" {
		s.authSvc.PickupLimiter.RecordFailure(ip)
		writeError(w, http.StatusNotFound, "取件码无效")
		return
	}
	s.authSvc.PickupLimiter.RecordSuccess(ip)

	// Text-only burn-after-reading pickup decrements count on pickup retrieval
	if !sh.Locked && len(sh.Items) == 0 && !sh.IsDir && sh.TextContent != "" {
		newCount, err := s.shareSvc.ConsumeDownload(r.Context(), sh.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		sh.Downloads = newCount
	}
	writeJSON(w, http.StatusOK, sh)
}

func (s *Server) handlePublicShareInfo(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	sh, err := s.shareSvc.LookupPublic(r.Context(), token, s.unlockCookieFor(r, token))
	if err != nil {
		writeErr(w, err)
		return
	}
	if sh.Kind == "dropzone" {
		writeError(w, http.StatusForbidden, "dropzone cannot be read via share endpoint")
		return
	}
	// Unlocked text-only shares with max_downloads consume 1 retrieval (burn-after-reading).
	if r.Method != http.MethodHead && !sh.Locked && len(sh.Items) == 0 && !sh.IsDir && sh.TextContent != "" &&
		sh.MaxDownloads != nil && *sh.MaxDownloads > 0 {
		newCount, err := s.shareSvc.ConsumeDownload(r.Context(), sh.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		sh.Downloads = newCount
	}
	writeJSON(w, http.StatusOK, sh)
}

func (s *Server) handlePublicShareUnlock(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if ok, banned := s.authSvc.PickupLimiter.Allow(ip); !ok {
		if banned {
			writeError(w, http.StatusTooManyRequests, "密码尝试次数过多，IP 已临时封禁")
			return
		}
		writeError(w, http.StatusTooManyRequests, "请求过于频繁")
		return
	}
	token := r.PathValue("token")
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	shareID, sig, err := s.shareSvc.Unlock(r.Context(), token, body.Password)
	if err != nil {
		s.authSvc.PickupLimiter.RecordFailure(ip)
		writeErr(w, err)
		return
	}
	s.authSvc.PickupLimiter.RecordSuccess(ip)
	auth.SetShareUnlockCookie(w, r, shareID, sig)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePublicShareList(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	relPath := r.URL.Query().Get("path")
	cursor := r.URL.Query().Get("cursor")
	h, sa, err := s.guard.ForShare(r.Context(), token, s.unlockCookieFor(r, token), relPath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	if h == nil {
		// Item-based share (not a directory share)
		sh, err := s.shareSvc.LookupPublic(r.Context(), token, s.unlockCookieFor(r, token))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": sh.Items, "entries": []vfs.Entry{}})
		return
	}
	entries, next, err := h.List(r.Context(), relPath, cursor, 200)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"share_id": sa.ShareID, "path": relPath, "entries": entries, "next": next})
}

func (s *Server) handlePublicShareItem(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	itemID, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid item id")
		return
	}
	wantInline := r.URL.Query().Get("inline") == "1"

	h, sa, _, name, err := s.guard.ForShareItem(r.Context(), token, s.unlockCookieFor(r, token), itemID)
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := h.Stat(r.Context(), "")
	if err != nil {
		writeErr(w, err)
		return
	}
	// Atomically consume download right before streaming (skip HEAD and non-zero Range continuations)
	if shouldConsumeDownload(r) {
		if _, err := s.shareSvc.ConsumeDownload(r.Context(), sa.ShareID); err != nil {
			writeErr(w, err)
			return
		}
	}
	rc, err := h.Open(r.Context(), "")
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()
	s.serveSafeContent(w, r, rc, name, st.ModTime, wantInline)
}

func (s *Server) handlePublicShareDirFile(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	relPath := r.URL.Query().Get("path")
	wantInline := r.URL.Query().Get("inline") == "1"

	h, sa, err := s.guard.ForShare(r.Context(), token, s.unlockCookieFor(r, token), relPath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}
	if h == nil {
		writeError(w, http.StatusNotFound, "not a directory share")
		return
	}
	st, err := h.Stat(r.Context(), relPath)
	if err != nil {
		writeErr(w, err)
		return
	}
	if st.IsDir {
		writeError(w, http.StatusBadRequest, "path is a directory")
		return
	}
	if shouldConsumeDownload(r) {
		if _, err := s.shareSvc.ConsumeDownload(r.Context(), sa.ShareID); err != nil {
			writeErr(w, err)
			return
		}
	}
	rc, err := h.Open(r.Context(), relPath)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()
	s.serveSafeContent(w, r, rc, st.Name, st.ModTime, wantInline)
}

func (s *Server) handlePublicShareZip(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	unlock := s.unlockCookieFor(r, token)
	subpath := r.URL.Query().Get("path")

	h, sa, err := s.guard.ForShare(r.Context(), token, unlock, subpath, access.PermRead)
	if err != nil {
		writeErr(w, err)
		return
	}

	// For item-based shares, resolve ALL item handles BEFORE consuming the download count
	// so that the final allowed download succeeds!
	var zipItems []zipstream.NamedItem
	if h == nil {
		sh, err := s.shareSvc.LookupPublic(r.Context(), token, unlock)
		if err != nil {
			writeErr(w, err)
			return
		}
		for _, it := range sh.Items {
			ih, _, _, name, err := s.guard.ForShareItem(r.Context(), token, unlock, it.ID)
			if err != nil {
				continue
			}
			zipItems = append(zipItems, zipstream.NamedItem{Handle: ih, RelPath: "", ZipName: name})
		}
	}

	if r.Method != http.MethodHead {
		if _, err := s.shareSvc.ConsumeDownload(r.Context(), sa.ShareID); err != nil {
			writeErr(w, err)
			return
		}
	}

	s.activeDownloads.Add(1)
	defer s.activeDownloads.Add(-1)

	if h != nil {
		dlName := sa.Title + ".zip"
		if subpath != "" {
			dlName = path.Base(subpath) + ".zip"
		}
		_ = zipstream.StreamPaths(r.Context(), w, h, []string{subpath}, dlName)
		return
	}
	_ = zipstream.StreamItems(r.Context(), w, zipItems, sa.Title+".zip")
}

func (s *Server) uploadTempDir() string {
	if s.cfg != nil {
		dir := s.cfg.UploadsDir()
		_ = os.MkdirAll(dir, 0o755)
		return dir
	}
	return os.TempDir()
}

func (s *Server) handlePublicGuestSend(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if ok, _ := s.authSvc.PickupLimiter.Allow(ip); !ok {
		writeError(w, http.StatusTooManyRequests, "请求过于频繁")
		return
	}
	pol := s.shareSvc.GuestPolicy(r.Context())
	if !pol.UploadEnabled {
		writeError(w, http.StatusForbidden, "访客匿名寄件已关闭")
		return
	}

	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid multipart")
			return
		}
		type bufferedFile struct {
			name    string
			tmpPath string
			size    int64
		}
		var (
			title, text, sender string
			expireSec, maxDl    int64
			buffered            []bufferedFile
			totalBytes          int64
			maxSingleFile       int64
		)
		defer func() {
			for _, bf := range buffered {
				_ = os.Remove(bf.tmpPath)
			}
		}()

		usedQuota := s.shareSvc.GuestQuotaUsed(r.Context())
		tmpDir := s.uploadTempDir()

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
				b, _ := io.ReadAll(io.LimitReader(part, 128*1024))
				val := string(b)
				switch part.FormName() {
				case "title":
					title = val
				case "text":
					text = val
				case "sender":
					sender = strings.TrimSpace(val)
				case "expire_seconds":
					expireSec, _ = strconv.ParseInt(strings.TrimSpace(val), 10, 64)
				case "max_downloads":
					maxDl, _ = strconv.ParseInt(strings.TrimSpace(val), 10, 64)
				}
				_ = part.Close()
				continue
			}

			var limit int64
			if pol.MaxFileSize > 0 {
				limit = pol.MaxFileSize
			}
			if pol.Quota > 0 {
				rem := pol.Quota - (usedQuota + totalBytes)
				if rem <= 0 {
					_ = part.Close()
					writeError(w, http.StatusRequestEntityTooLarge, "超出访客总存储配额")
					return
				}
				if limit == 0 || rem < limit {
					limit = rem
				}
			}
			var reader io.Reader = part
			if limit > 0 {
				reader = io.LimitReader(part, limit+1)
			}

			tf, err := os.CreateTemp(tmpDir, "guest-send-*")
			if err != nil {
				_ = part.Close()
				writeError(w, http.StatusInternalServerError, "temp file error")
				return
			}
			written, copyErr := vfs.CopyBuffered(tf, reader)
			closeErr := tf.Close()
			_ = part.Close()
			if copyErr != nil || closeErr != nil {
				_ = os.Remove(tf.Name())
				writeError(w, http.StatusInternalServerError, "upload failed")
				return
			}
			if pol.MaxFileSize > 0 && written > pol.MaxFileSize {
				_ = os.Remove(tf.Name())
				writeError(w, http.StatusRequestEntityTooLarge, "文件超出访客单文件大小限制")
				return
			}
			if pol.Quota > 0 && usedQuota+totalBytes+written > pol.Quota {
				_ = os.Remove(tf.Name())
				writeError(w, http.StatusRequestEntityTooLarge, "超出访客总存储配额")
				return
			}
			totalBytes += written
			if written > maxSingleFile {
				maxSingleFile = written
			}
			buffered = append(buffered, bufferedFile{
				name:    part.FileName(),
				tmpPath: tf.Name(),
				size:    written,
			})
		}

		if len(buffered) == 0 && strings.TrimSpace(text) == "" {
			writeError(w, http.StatusBadRequest, "请提供文本或文件")
			return
		}

		sh, err := s.shareSvc.CreateGuestShareWithTotal(r.Context(), ip, title, text, expireSec, maxDl, maxSingleFile, totalBytes)
		if err != nil {
			writeErr(w, err)
			return
		}

		for _, bf := range buffered {
			fh, err := os.Open(bf.tmpPath)
			if err != nil {
				_ = s.shareSvc.DeleteShare(r.Context(), sh.ID, 0, true)
				writeError(w, http.StatusInternalServerError, "upload failed")
				return
			}
			item, err := s.shareSvc.AddManagedFile(r.Context(), sh.ID, bf.name, bf.size, fh)
			_ = fh.Close()
			if err != nil {
				_ = s.shareSvc.DeleteShare(r.Context(), sh.ID, 0, true)
				writeErr(w, err)
				return
			}
			sh.Items = append(sh.Items, *item)
		}
		for _, item := range sh.Items {
			// Record into unified Inbox with full metadata!
			_, _ = s.shareSvc.AddInboxItem(r.Context(), share.InboxItem{
				Source:  "guest",
				ShareID: sh.ID,
				Sender:  sender,
				Note:    text,
				MountID: access.ManagedMountID,
				Path:    item.Path,
				Name:    item.Name,
				Size:    item.Size,
				Mime:    item.Mime,
			})
		}
		writeJSON(w, http.StatusCreated, sh)
		return
	}

	// JSON text-only guest send
	var body struct {
		Title         string `json:"title"`
		Text          string `json:"text"`
		ExpireSeconds int64  `json:"expire_seconds"`
		MaxDownloads  int64  `json:"max_downloads"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeError(w, http.StatusBadRequest, "文本内容不能为空")
		return
	}
	sh, err := s.shareSvc.CreateGuestShare(r.Context(), ip, body.Title, body.Text, body.ExpireSeconds, body.MaxDownloads, int64(len(body.Text)))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) handlePublicDropzoneInfo(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	sh, err := s.shareSvc.LookupPublic(r.Context(), token, s.unlockCookieFor(r, token))
	if err != nil {
		writeErr(w, err)
		return
	}
	if sh.Kind != "dropzone" {
		writeError(w, http.StatusNotFound, "dropzone not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":            sh.ID,
		"title":         sh.Title,
		"minimal":       sh.Minimal,
		"has_password":  sh.HasPassword,
		"locked":        sh.Locked,
		"expires_at":    sh.ExpiresAt,
		"max_file_size": sh.MaxFileSize,
	})
}

func uniqueDropName(cleanName string) string {
	return uniqueSafeFilename(cleanName)
}

func (s *Server) handlePublicDropzoneSubmit(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	unlock := s.unlockCookieFor(r, token)
	h, sa, err := s.guard.ForShare(r.Context(), token, unlock, "", access.PermWrite)
	if err != nil {
		writeErr(w, err)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "multipart form required")
		return
	}

	var maxFile, maxTotal int64
	if sa.MaxFileSize != nil && *sa.MaxFileSize > 0 {
		maxFile = *sa.MaxFileSize
	}
	if sa.MaxTotalSize != nil && *sa.MaxTotalSize > 0 {
		maxTotal = *sa.MaxTotalSize
	}

	type bufferedDrop struct {
		origName string
		saveName string
		tmpPath  string
		size     int64
	}
	var (
		sender, note string
		buffered     []bufferedDrop
		runningTotal = sa.TotalUploaded
	)
	defer func() {
		for _, bf := range buffered {
			_ = os.Remove(bf.tmpPath)
		}
	}()

	tmpDir := s.uploadTempDir()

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
			b, _ := io.ReadAll(io.LimitReader(part, 16*1024))
			switch part.FormName() {
			case "sender":
				sender = strings.TrimSpace(string(b))
			case "note":
				note = strings.TrimSpace(string(b))
			}
			_ = part.Close()
			continue
		}

		safeBase := path.Base(strings.ReplaceAll(part.FileName(), `\`, "/"))
		cleanName, cerr := vfs.CleanRel(safeBase)
		if cerr != nil || cleanName == "" {
			_ = part.Close()
			writeError(w, http.StatusBadRequest, "invalid filename")
			return
		}

		var limit int64
		if maxFile > 0 {
			limit = maxFile
		}
		if maxTotal > 0 {
			rem := maxTotal - runningTotal
			if rem <= 0 {
				_ = part.Close()
				writeError(w, http.StatusRequestEntityTooLarge, "dropzone max_total_size exceeded")
				return
			}
			if limit == 0 || rem < limit {
				limit = rem
			}
		}
		var reader io.Reader = part
		if limit > 0 {
			reader = io.LimitReader(part, limit+1)
		}

		tf, err := os.CreateTemp(tmpDir, "drop-submit-*")
		if err != nil {
			_ = part.Close()
			writeError(w, http.StatusInternalServerError, "temp file error")
			return
		}
		written, copyErr := vfs.CopyBuffered(tf, reader)
		closeErr := tf.Close()
		_ = part.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tf.Name())
			writeError(w, http.StatusInternalServerError, "save failed")
			return
		}
		if maxFile > 0 && written > maxFile {
			_ = os.Remove(tf.Name())
			writeError(w, http.StatusRequestEntityTooLarge, "file exceeds dropzone max_file_size")
			return
		}
		if maxTotal > 0 && runningTotal+written > maxTotal {
			_ = os.Remove(tf.Name())
			writeError(w, http.StatusRequestEntityTooLarge, "dropzone max_total_size exceeded")
			return
		}

		runningTotal += written
		buffered = append(buffered, bufferedDrop{
			origName: cleanName,
			saveName: uniqueDropName(cleanName),
			tmpPath:  tf.Name(),
			size:     written,
		})
	}

	if len(buffered) == 0 {
		writeError(w, http.StatusBadRequest, "no files uploaded")
		return
	}

	count := 0
	for _, bf := range buffered {
		fh, err := os.Open(bf.tmpPath)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "save failed")
			return
		}
		wc, err := h.Create(r.Context(), bf.saveName, bf.size)
		if err != nil {
			_ = fh.Close()
			writeErr(w, err)
			return
		}
		written, copyErr := vfs.CopyBuffered(wc, fh)
		closeErr := wc.Close()
		_ = fh.Close()
		if copyErr != nil || closeErr != nil {
			_ = h.Remove(r.Context(), bf.saveName, false)
			writeError(w, http.StatusInternalServerError, "save failed")
			return
		}
		if (maxFile > 0 && written > maxFile) || (maxTotal > 0 && sa.TotalUploaded+written > maxTotal) {
			_ = h.Remove(r.Context(), bf.saveName, false)
			writeError(w, http.StatusRequestEntityTooLarge, "file exceeds dropzone size limit")
			return
		}
		sa.TotalUploaded += written

		fullPath := bf.saveName
		if sa.RootPath != "" {
			fullPath = sa.RootPath + "/" + bf.saveName
		}
		_, _ = s.shareSvc.AddInboxItem(r.Context(), share.InboxItem{
			Source:  "dropzone",
			ShareID: sa.ShareID,
			Sender:  sender,
			Note:    note,
			MountID: sa.MountID,
			Path:    fullPath,
			Name:    bf.origName,
			Size:    written,
			Mime:    vfs.GuessMime(bf.origName),
			OwnerID: sa.OwnerID,
		})
		count++
	}
	// Minimal dropzone response: confirm delivery without echoing any share/download links!
	writeJSON(w, http.StatusCreated, map[string]any{"delivered": true, "count": count})
}

func (s *Server) handlePublicMemo(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSuffix(r.PathValue("uid"), ".md")
	p := s.resolvePrincipal(r)
	m, err := s.memoSvc.GetByUID(r.Context(), p, uid)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handlePublicMemoRaw(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSuffix(r.PathValue("uid"), ".md")
	s.serveMemoRawMarkdown(w, r, uid)
}

func (s *Server) handleDirectMemoPage(w http.ResponseWriter, r *http.Request) {
	rawUID := r.PathValue("uid")
	if strings.HasSuffix(rawUID, ".md") || r.URL.Query().Get("raw") == "1" || wantsRawMarkdown(r) {
		s.serveMemoRawMarkdown(w, r, strings.TrimSuffix(rawUID, ".md"))
		return
	}
	if s.assets != nil {
		s.assets.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) handleDirectFileRaw(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	h, sa, _, name, err := s.guard.ForShareSoleItem(r.Context(), token, s.unlockCookieFor(r, token))
	if err != nil {
		writeErr(w, err)
		return
	}
	st, err := h.Stat(r.Context(), "")
	if err != nil {
		writeErr(w, err)
		return
	}
	if st.IsDir {
		writeError(w, http.StatusBadRequest, "direct raw link does not support directories")
		return
	}
	if shouldConsumeDownload(r) {
		if _, err := s.shareSvc.ConsumeDownload(r.Context(), sa.ShareID); err != nil {
			writeErr(w, err)
			return
		}
	}
	rc, err := h.Open(r.Context(), "")
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()

	forceDownload := r.URL.Query().Get("download") == "1"
	s.serveDirectRawContent(w, r, rc, name, st.ModTime, !sa.HasPassword, forceDownload)
}

func wantsRawMarkdown(r *http.Request) bool {
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "text/markdown") {
		return true
	}
	if strings.Contains(accept, "text/html") {
		return false
	}
	// AI agents, curl, python-requests, wget typically send Accept: */* or text/plain or empty
	return accept == "" || accept == "*/*" || strings.Contains(accept, "text/plain")
}

func (s *Server) serveMemoRawMarkdown(w http.ResponseWriter, r *http.Request, uid string) {
	p := s.resolvePrincipal(r)
	m, err := s.memoSvc.GetByUID(r.Context(), p, uid)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, m.Content)
	if !strings.HasSuffix(m.Content, "\n") {
		_, _ = io.WriteString(w, "\n")
	}
}

func (s *Server) handlePublicMemoAttachment(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	attID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	p := s.resolvePrincipal(r)
	m, err := s.memoSvc.GetByUID(r.Context(), p, uid)
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, att := range m.Attachments {
		if att.ID == attID {
			s.serveAttachment(w, r, p, att, true)
			return
		}
	}
	writeError(w, http.StatusNotFound, "attachment not found")
}
