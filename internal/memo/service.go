package memo

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

var (
	ErrNotFound = errors.New("memo: not found")
)

type Attachment struct {
	ID      int64  `json:"id,omitempty"`
	MountID string `json:"mount_id"`
	Path    string `json:"path"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Mime    string `json:"mime"`
}

type Memo struct {
	ID          int64        `json:"id"`
	UID         string       `json:"uid"`
	CreatorID   int64        `json:"creator_id"`
	CreatorName string       `json:"creator_name,omitempty"`
	Content     string       `json:"content"`
	Visibility  string       `json:"visibility"` // private | protected | public
	Pinned      bool         `json:"pinned"`
	Archived    bool         `json:"archived"`
	Tags        []string     `json:"tags"`
	Attachments []Attachment `json:"attachments"`
	CreatedAt   int64        `json:"created_at"`
	UpdatedAt   int64        `json:"updated_at"`
}

type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

type DayCount struct {
	Date  string `json:"date"`
	Count int    `json:"count"`
}

type CreateReq struct {
	Content     string       `json:"content"`
	Visibility  string       `json:"visibility"`
	Pinned      bool         `json:"pinned"`
	Attachments []Attachment `json:"attachments"`
}

type UpdateReq struct {
	Content     *string       `json:"content,omitempty"`
	Visibility  *string       `json:"visibility,omitempty"`
	Pinned      *bool         `json:"pinned,omitempty"`
	Archived    *bool         `json:"archived,omitempty"`
	Attachments *[]Attachment `json:"attachments,omitempty"`
}

type ListOpts struct {
	Query      string
	Tag        string
	Visibility string
	Archived   bool
	Cursor     int64 // created_at or id cursor
	Limit      int
	Date       string // optional YYYY-MM-DD filter
}

type Service struct {
	db    *store.DB
	guard *access.Guard
}

func New(db *store.DB, guard *access.Guard) *Service {
	return &Service{db: db, guard: guard}
}

func newUID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func normalizeVisibility(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "public":
		return "public"
	case "protected":
		return "protected"
	default:
		return "private"
	}
}

func hasMemoScope(p access.Principal) bool {
	return p.HasScope("memos") || p.HasScope("mcp")
}

func (s *Service) validateAttachments(ctx context.Context, p access.Principal, atts []Attachment, existing []Attachment) ([]Attachment, error) {
	if len(atts) == 0 {
		return nil, nil
	}
	existingManaged := make(map[string]bool)
	for _, ex := range existing {
		if ex.MountID == access.ManagedMountID {
			if c, err := vfs.CleanRel(ex.Path); err == nil && c != "" {
				existingManaged[c] = true
			}
		}
	}
	userPrefix := fmt.Sprintf("memos/%d/", p.UserID)
	out := make([]Attachment, len(atts))
	for i, att := range atts {
		cleaned, err := vfs.CleanRel(att.Path)
		if err != nil || cleaned == "" {
			return nil, access.ErrForbidden
		}
		if att.MountID == access.ManagedMountID {
			if !existingManaged[cleaned] && (p.UserID <= 0 || !strings.HasPrefix(cleaned, userPrefix)) {
				return nil, access.ErrForbidden
			}
			att.Path = cleaned
		} else {
			if s.guard == nil {
				return nil, access.ErrForbidden
			}
			_, normPath, err := s.guard.ForUser(ctx, p, att.MountID, cleaned, access.PermRead)
			if err != nil {
				return nil, err
			}
			att.Path = normPath
		}
		out[i] = att
	}
	return out, nil
}

func cleanTrustedAttachments(atts []Attachment) ([]Attachment, error) {
	if len(atts) == 0 {
		return nil, nil
	}
	out := make([]Attachment, len(atts))
	for i, att := range atts {
		cleaned, err := vfs.CleanRel(att.Path)
		if err != nil || cleaned == "" {
			return nil, access.ErrForbidden
		}
		att.Path = cleaned
		out[i] = att
	}
	return out, nil
}

func (s *Service) Create(ctx context.Context, p access.Principal, req CreateReq) (*Memo, error) {
	return s.createInternal(ctx, p, req, false)
}

// CreateWithTrustedAttachments creates a memo whose attachments were already authorized server-side
// (e.g., attaching an inbox item after verifying inbox ownership).
func (s *Service) CreateWithTrustedAttachments(ctx context.Context, p access.Principal, req CreateReq) (*Memo, error) {
	return s.createInternal(ctx, p, req, true)
}

func (s *Service) createInternal(ctx context.Context, p access.Principal, req CreateReq, trustedAttachments bool) (*Memo, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	if !hasMemoScope(p) {
		return nil, access.ErrForbidden
	}
	content := strings.TrimSpace(req.Content)
	if content == "" && len(req.Attachments) == 0 {
		return nil, errors.New("memo content or attachment is required")
	}

	var atts []Attachment
	var err error
	if trustedAttachments {
		atts, err = cleanTrustedAttachments(req.Attachments)
	} else {
		atts, err = s.validateAttachments(ctx, p, req.Attachments, nil)
	}
	if err != nil {
		return nil, err
	}

	vis := normalizeVisibility(req.Visibility)
	tags := ExtractTags(content)
	uid := newUID()
	now := time.Now().Unix()
	pinInt := 0
	if req.Pinned {
		pinInt = 1
	}

	var memoID int64
	err = s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO memos(uid, creator_id, content, visibility, pinned, archived, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, 0, ?, ?)
		`, uid, p.UserID, content, vis, pinInt, now, now)
		if err != nil {
			return err
		}
		memoID, _ = res.LastInsertId()
		for _, tag := range tags {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO memo_tags(memo_id, tag) VALUES(?, ?)", memoID, tag); err != nil {
				return err
			}
		}
		for i := range atts {
			att := atts[i]
			ares, err := tx.ExecContext(ctx, `
				INSERT INTO memo_attachments(memo_id, mount_id, path, name, size, mime)
				VALUES(?, ?, ?, ?, ?, ?)
			`, memoID, att.MountID, att.Path, att.Name, att.Size, att.Mime)
			if err != nil {
				return err
			}
			atts[i].ID, _ = ares.LastInsertId()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if tags == nil {
		tags = []string{}
	}
	if atts == nil {
		atts = []Attachment{}
	}
	return &Memo{
		ID:          memoID,
		UID:         uid,
		CreatorID:   p.UserID,
		CreatorName: p.Username,
		Content:     content,
		Visibility:  vis,
		Pinned:      req.Pinned,
		Tags:        tags,
		Attachments: atts,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

func (s *Service) Update(ctx context.Context, p access.Principal, id int64, req UpdateReq) (*Memo, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	if !hasMemoScope(p) {
		return nil, access.ErrForbidden
	}
	existing, err := s.GetByID(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if existing.CreatorID != p.UserID && !p.IsAdmin() {
		return nil, access.ErrForbidden
	}

	var validatedAtts []Attachment
	if req.Attachments != nil {
		validatedAtts, err = s.validateAttachments(ctx, p, *req.Attachments, existing.Attachments)
		if err != nil {
			return nil, err
		}
	}

	content := existing.Content
	if req.Content != nil {
		content = strings.TrimSpace(*req.Content)
	}
	vis := existing.Visibility
	if req.Visibility != nil {
		vis = normalizeVisibility(*req.Visibility)
	}
	pinned := existing.Pinned
	if req.Pinned != nil {
		pinned = *req.Pinned
	}
	archived := existing.Archived
	if req.Archived != nil {
		archived = *req.Archived
	}
	now := time.Now().Unix()
	pinInt, archInt := 0, 0
	if pinned {
		pinInt = 1
	}
	if archived {
		archInt = 1
	}

	tags := ExtractTags(content)
	err = s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE memos SET content = ?, visibility = ?, pinned = ?, archived = ?, updated_at = ?
			WHERE id = ?
		`, content, vis, pinInt, archInt, now, id); err != nil {
			return err
		}
		if req.Content != nil {
			if _, err := tx.ExecContext(ctx, "DELETE FROM memo_tags WHERE memo_id = ?", id); err != nil {
				return err
			}
			for _, tag := range tags {
				if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO memo_tags(memo_id, tag) VALUES(?, ?)", id, tag); err != nil {
					return err
				}
			}
		}
		if req.Attachments != nil {
			if _, err := tx.ExecContext(ctx, "DELETE FROM memo_attachments WHERE memo_id = ?", id); err != nil {
				return err
			}
			for _, att := range validatedAtts {
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO memo_attachments(memo_id, mount_id, path, name, size, mime)
					VALUES(?, ?, ?, ?, ?, ?)
				`, id, att.MountID, att.Path, att.Name, att.Size, att.Mime); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetByID(ctx, p, id)
}

func (s *Service) Delete(ctx context.Context, p access.Principal, id int64) error {
	if p.IsAnonymous {
		return access.ErrUnauthenticated
	}
	if !hasMemoScope(p) {
		return access.ErrForbidden
	}
	existing, err := s.GetByID(ctx, p, id)
	if err != nil {
		return err
	}
	if existing.CreatorID != p.UserID && !p.IsAdmin() {
		return access.ErrForbidden
	}

	// Collect managed memo files under memos/<uid>/ for post-delete cleanup
	creatorPrefix := fmt.Sprintf("memos/%d/", existing.CreatorID)
	callerPrefix := fmt.Sprintf("memos/%d/", p.UserID)
	candidates := make(map[string]struct{})
	for _, att := range existing.Attachments {
		if att.MountID != access.ManagedMountID {
			continue
		}
		cleaned, cerr := vfs.CleanRel(att.Path)
		if cerr != nil || cleaned == "" {
			continue
		}
		if strings.HasPrefix(cleaned, creatorPrefix) || (p.UserID > 0 && strings.HasPrefix(cleaned, callerPrefix)) {
			candidates[cleaned] = struct{}{}
		}
	}

	if _, err := s.db.WriteExec(ctx, "DELETE FROM memos WHERE id = ?", id); err != nil {
		return err
	}

	// Remove managed files attached exclusively to the deleted memo
	if len(candidates) > 0 && s.guard != nil {
		if h, herr := s.guard.ForManaged(ctx, "", access.PermDelete); herr == nil {
			for relPath := range candidates {
				var refCount int
				err := s.db.Read.QueryRowContext(ctx,
					"SELECT COUNT(*) FROM memo_attachments WHERE mount_id = ? AND path = ?",
					access.ManagedMountID, relPath,
				).Scan(&refCount)
				if err == nil && refCount == 0 {
					_ = h.Remove(ctx, relPath, false)
				}
			}
		}
	}
	return nil
}

func (s *Service) AddAttachment(ctx context.Context, p access.Principal, memoID int64, att Attachment) (*Attachment, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	if !hasMemoScope(p) {
		return nil, access.ErrForbidden
	}
	existing, err := s.GetByID(ctx, p, memoID)
	if err != nil {
		return nil, err
	}
	if existing.CreatorID != p.UserID && !p.IsAdmin() {
		return nil, access.ErrForbidden
	}
	cleaned, err := vfs.CleanRel(att.Path)
	if err != nil || cleaned == "" {
		return nil, access.ErrForbidden
	}
	att.Path = cleaned
	res, err := s.db.WriteExec(ctx, `
		INSERT INTO memo_attachments(memo_id, mount_id, path, name, size, mime)
		VALUES(?, ?, ?, ?, ?, ?)
	`, memoID, att.MountID, att.Path, att.Name, att.Size, att.Mime)
	if err != nil {
		return nil, err
	}
	att.ID, _ = res.LastInsertId()
	return &att, nil
}

const memoSelectBase = `
	SELECT m.id, m.uid, m.creator_id, COALESCE(u.username, ''), m.content, m.visibility,
	       m.pinned, m.archived, m.created_at, m.updated_at,
	       COALESCE((SELECT json_group_array(tag) FROM memo_tags WHERE memo_id = m.id), '[]') AS tags_json,
	       COALESCE((SELECT json_group_array(json_object(
	         'id', id, 'mount_id', mount_id, 'path', path, 'name', name, 'size', size, 'mime', mime
	       )) FROM memo_attachments WHERE memo_id = m.id), '[]') AS atts_json
	FROM memos m
	LEFT JOIN users u ON u.id = m.creator_id
`

func (s *Service) GetByID(ctx context.Context, p access.Principal, id int64) (*Memo, error) {
	if !p.IsAnonymous && !hasMemoScope(p) {
		return nil, access.ErrForbidden
	}
	row := s.db.Read.QueryRowContext(ctx, memoSelectBase+" WHERE m.id = ?", id)
	m, err := scanMemoRow(row)
	if err != nil {
		return nil, err
	}
	if !canViewMemo(p, m) {
		return nil, access.ErrForbidden
	}
	return m, nil
}

func (s *Service) GetByUID(ctx context.Context, p access.Principal, uid string) (*Memo, error) {
	row := s.db.Read.QueryRowContext(ctx, memoSelectBase+" WHERE m.uid = ?", uid)
	m, err := scanMemoRow(row)
	if err != nil {
		return nil, err
	}
	if !p.IsAnonymous && !hasMemoScope(p) && m.Visibility != "public" {
		return nil, access.ErrForbidden
	}
	if !canViewMemo(p, m) {
		if p.IsAnonymous {
			return nil, access.ErrUnauthenticated
		}
		return nil, access.ErrForbidden
	}
	return m, nil
}

func canViewMemo(p access.Principal, m *Memo) bool {
	if m.Visibility == "public" {
		return true
	}
	if p.IsAnonymous {
		return false
	}
	if m.Visibility == "protected" {
		return true
	}
	return m.CreatorID == p.UserID || p.IsAdmin()
}

// List queries memos in a SINGLE SQL query (avoiding N+1 via json_group_array),
// using FTS5 trigram for >= 3-rune tokens and escaped LIKE for 1-2-rune tokens.
func (s *Service) List(ctx context.Context, p access.Principal, opts ListOpts) ([]Memo, int64, error) {
	if !p.IsAnonymous && !hasMemoScope(p) {
		return nil, 0, access.ErrForbidden
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	var joins strings.Builder
	var where []string
	var args []any

	// Visibility filter
	if p.IsAnonymous {
		where = append(where, "m.visibility = 'public'")
	} else {
		where = append(where, "(m.creator_id = ? OR m.visibility IN ('protected', 'public'))")
		args = append(args, p.UserID)
	}

	if opts.Archived {
		where = append(where, "m.archived = 1")
	} else {
		where = append(where, "m.archived = 0")
	}

	if opts.Visibility != "" {
		where = append(where, "m.visibility = ?")
		args = append(args, normalizeVisibility(opts.Visibility))
	}

	if opts.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM memo_tags mt WHERE mt.memo_id = m.id AND LOWER(mt.tag) = LOWER(?))")
		args = append(args, strings.TrimPrefix(strings.TrimSpace(opts.Tag), "#"))
	}

	if opts.Date != "" {
		if t, err := time.ParseInLocation("2006-01-02", opts.Date, time.Local); err == nil {
			start := t.Unix()
			end := t.AddDate(0, 0, 1).Unix()
			where = append(where, "m.created_at >= ? AND m.created_at < ?")
			args = append(args, start, end)
		}
	}

	if opts.Cursor > 0 {
		var curPinned int
		var curCreatedAt int64
		curQuery := "SELECT pinned, created_at FROM memos WHERE id = ?"
		curArgs := []any{opts.Cursor}
		if p.IsAnonymous {
			curQuery += " AND visibility = 'public'"
		} else {
			curQuery += " AND (creator_id = ? OR visibility IN ('protected', 'public'))"
			curArgs = append(curArgs, p.UserID)
		}
		err := s.db.Read.QueryRowContext(ctx, curQuery, curArgs...).Scan(&curPinned, &curCreatedAt)
		if err == nil {
			where = append(where, "((m.pinned < ?) OR (m.pinned = ? AND m.created_at < ?) OR (m.pinned = ? AND m.created_at = ? AND m.id < ?))")
			args = append(args, curPinned, curPinned, curCreatedAt, curPinned, curCreatedAt, opts.Cursor)
		} else if errors.Is(err, sql.ErrNoRows) {
			where = append(where, "m.id < ?")
			args = append(args, opts.Cursor)
		} else {
			return nil, 0, err
		}
	}

	q := strings.TrimSpace(strings.ReplaceAll(opts.Query, "\x00", ""))
	if q != "" {
		tokens := strings.Fields(q)
		var ftsTerms []string
		var likeTerms []string
		for _, tok := range tokens {
			if utf8.RuneCountInString(tok) >= 3 {
				ftsTerms = append(ftsTerms, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"`)
			} else {
				likeTerms = append(likeTerms, tok)
			}
		}
		if len(ftsTerms) > 0 {
			joins.WriteString(" JOIN memo_fts f ON f.rowid = m.id ")
			where = append(where, "memo_fts MATCH ?")
			args = append(args, strings.Join(ftsTerms, " AND "))
		}
		for _, lt := range likeTerms {
			escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(lt)
			where = append(where, `m.content LIKE ? ESCAPE '\'`)
			args = append(args, "%"+escaped+"%")
		}
	}

	sqlStr := memoSelectBase + joins.String() + " WHERE " + strings.Join(where, " AND ") +
		" ORDER BY m.pinned DESC, m.created_at DESC, m.id DESC LIMIT ?"
	args = append(args, limit+1)

	rows, err := s.db.Read.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]Memo, 0, limit)
	for rows.Next() {
		m, err := scanMemoCommon(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	var nextCursor int64
	if len(out) > limit {
		out = out[:limit]
		nextCursor = out[len(out)-1].ID
	}
	return out, nextCursor, nil
}

func (s *Service) ListTags(ctx context.Context, p access.Principal) ([]TagCount, error) {
	if !p.IsAnonymous && !hasMemoScope(p) {
		return nil, access.ErrForbidden
	}
	q := `
		SELECT mt.tag, COUNT(*) as cnt
		FROM memo_tags mt
		JOIN memos m ON m.id = mt.memo_id
		WHERE m.archived = 0 AND `
	var args []any
	if p.IsAnonymous {
		q += "m.visibility = 'public'"
	} else {
		q += "(m.creator_id = ? OR m.visibility IN ('protected', 'public'))"
		args = append(args, p.UserID)
	}
	q += " GROUP BY mt.tag ORDER BY cnt DESC, mt.tag ASC LIMIT 100"

	rows, err := s.db.Read.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TagCount{}
	for rows.Next() {
		var tc TagCount
		if err := rows.Scan(&tc.Tag, &tc.Count); err != nil {
			return nil, err
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}

func (s *Service) ActivityHeatmap(ctx context.Context, p access.Principal, days int) ([]DayCount, error) {
	if !p.IsAnonymous && !hasMemoScope(p) {
		return nil, access.ErrForbidden
	}
	if days <= 0 || days > 365 {
		days = 112 // 16 weeks
	}
	since := time.Now().AddDate(0, 0, -days).Unix()
	q := `
		SELECT strftime('%Y-%m-%d', created_at, 'unixepoch', 'localtime') AS d, COUNT(*)
		FROM memos
		WHERE archived = 0 AND created_at >= ? AND `
	args := []any{since}
	if p.IsAnonymous {
		q += "visibility = 'public'"
	} else {
		q += "(creator_id = ? OR visibility IN ('protected', 'public'))"
		args = append(args, p.UserID)
	}
	q += " GROUP BY d ORDER BY d ASC"

	rows, err := s.db.Read.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DayCount{}
	for rows.Next() {
		var dc DayCount
		if err := rows.Scan(&dc.Date, &dc.Count); err != nil {
			return nil, err
		}
		out = append(out, dc)
	}
	return out, rows.Err()
}

// ShareAsCode creates a pickup code share containing the memo's text (and copies any attachments).
func (s *Service) ShareAsCode(ctx context.Context, p access.Principal, memoID int64, shareSvc *share.Service, expireSec, maxDownloads int64) (*share.Share, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	if !hasMemoScope(p) {
		return nil, access.ErrForbidden
	}
	m, err := s.GetByID(ctx, p, memoID)
	if err != nil {
		return nil, err
	}
	if expireSec <= 0 {
		expireSec = 24 * 3600
	}
	title := firstLineTitle(m.Content)
	sh, err := shareSvc.Create(ctx, p, share.CreateReq{
		Kind:          "code",
		Title:         title,
		TextContent:   m.Content,
		ExpireSeconds: expireSec,
		MaxDownloads:  maxDownloads,
	})
	if err != nil {
		return nil, err
	}
	// Copy attachments into managed share storage so recipients can download them safely
	for _, att := range m.Attachments {
		var h *access.Handle
		var rel string
		if att.MountID == access.ManagedMountID {
			h, err = s.guard.ForManaged(ctx, "", access.PermRead)
			rel = att.Path
		} else {
			h, rel, err = s.guard.ForUser(ctx, p, att.MountID, att.Path, access.PermRead)
		}
		if err != nil {
			continue
		}
		rc, err := h.Open(ctx, rel)
		if err != nil {
			continue
		}
		if item, err := shareSvc.AddManagedFile(ctx, sh.ID, att.Name, att.Size, rc); err == nil && item != nil {
			sh.Items = append(sh.Items, *item)
		}
		_ = rc.Close()
	}
	return sh, nil
}

func firstLineTitle(content string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
	line = strings.TrimLeft(line, "# ")
	runes := []rune(line)
	if len(runes) > 40 {
		return string(runes[:40]) + "…"
	}
	if line == "" {
		return "笔记分享"
	}
	return line
}

type scanner interface {
	Scan(dest ...any) error
}

func scanMemoRow(row *sql.Row) (*Memo, error) {
	m, err := scanMemoCommon(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func scanMemoCommon(sc scanner) (*Memo, error) {
	var (
		m        Memo
		pinned   int
		archived int
		tagsJSON string
		attsJSON string
	)
	if err := sc.Scan(
		&m.ID, &m.UID, &m.CreatorID, &m.CreatorName, &m.Content, &m.Visibility,
		&pinned, &archived, &m.CreatedAt, &m.UpdatedAt, &tagsJSON, &attsJSON,
	); err != nil {
		return nil, err
	}
	m.Pinned = pinned != 0
	m.Archived = archived != 0
	m.Tags = []string{}
	m.Attachments = []Attachment{}
	if tagsJSON != "" && tagsJSON != "[null]" {
		var rawTags []string
		if err := json.Unmarshal([]byte(tagsJSON), &rawTags); err == nil {
			for _, t := range rawTags {
				if t != "" {
					m.Tags = append(m.Tags, t)
				}
			}
		}
	}
	if attsJSON != "" && attsJSON != "[null]" {
		var rawAtts []Attachment
		if err := json.Unmarshal([]byte(attsJSON), &rawAtts); err == nil {
			for _, a := range rawAtts {
				if a.Name != "" || a.Path != "" {
					m.Attachments = append(m.Attachments, a)
				}
			}
		}
	}
	return &m, nil
}

func FormatSummary(m Memo) string {
	return fmt.Sprintf("[%s] %s", m.UID, firstLineTitle(m.Content))
}
