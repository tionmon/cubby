package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type User struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"`
	OIDCSub      string `json:"oidc_sub,omitempty"`
	Disabled     bool   `json:"disabled"`
	CreatedAt    int64  `json:"created_at"`
}

type MountRecord struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Driver   string            `json:"driver"`
	Config   map[string]string `json:"config,omitempty"`
	ReadOnly bool              `json:"read_only"`
	Direct   bool              `json:"direct"`
	Source   string            `json:"source"`
	Sort     int               `json:"sort"`
}

type ACLRule struct {
	ID         int64  `json:"id"`
	UserID     *int64 `json:"user_id"` // nil = anonymous
	Username   string `json:"username,omitempty"`
	MountID    string `json:"mount_id"`
	PathPrefix string `json:"path_prefix"`
	Perm       uint8  `json:"perm"`
}

type APIToken struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"user_id"`
	Name      string `json:"name"`
	Scopes    string `json:"scopes"`
	LastUsed  *int64 `json:"last_used,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

type StarItem struct {
	MountID   string `json:"mount_id"`
	Path      string `json:"path"`
	GroupName string `json:"group_name"`
	CreatedAt int64  `json:"created_at"`
}

type RecentItem struct {
	MountID string `json:"mount_id"`
	Path    string `json:"path"`
	TS      int64  `json:"ts"`
}

type AuditEntry struct {
	ID       int64  `json:"id"`
	TS       int64  `json:"ts"`
	UserID   *int64 `json:"user_id,omitempty"`
	Username string `json:"username,omitempty"`
	IP       string `json:"ip"`
	Action   string `json:"action"`
	Target   string `json:"target"`
}

// --- Users ---

func (db *DB) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

func (db *DB) CreateUser(ctx context.Context, username, passwordHash, role, oidcSub string) (*User, error) {
	now := time.Now().Unix()
	var sub any
	if oidcSub != "" {
		sub = oidcSub
	}
	res, err := db.WriteExec(ctx,
		"INSERT INTO users(username, password_hash, role, oidc_sub, disabled, created_at) VALUES(?, ?, ?, ?, 0, ?)",
		username, passwordHash, role, sub, now,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{
		ID:           id,
		Username:     username,
		PasswordHash: passwordHash,
		Role:         role,
		OIDCSub:      oidcSub,
		CreatedAt:    now,
	}, nil
}

func (db *DB) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	return scanUser(db.Read.QueryRowContext(ctx,
		"SELECT id, username, COALESCE(password_hash,''), role, COALESCE(oidc_sub,''), disabled, created_at FROM users WHERE username = ?",
		username,
	))
}

func (db *DB) GetUserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(db.Read.QueryRowContext(ctx,
		"SELECT id, username, COALESCE(password_hash,''), role, COALESCE(oidc_sub,''), disabled, created_at FROM users WHERE id = ?",
		id,
	))
}

func (db *DB) GetUserByOIDCSub(ctx context.Context, sub string) (*User, error) {
	return scanUser(db.Read.QueryRowContext(ctx,
		"SELECT id, username, COALESCE(password_hash,''), role, COALESCE(oidc_sub,''), disabled, created_at FROM users WHERE oidc_sub = ?",
		sub,
	))
}

func scanUser(row *sql.Row) (*User, error) {
	var u User
	var disabled int
	if err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.OIDCSub, &disabled, &u.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	u.Disabled = disabled != 0
	return &u, nil
}

func (db *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := db.Read.QueryContext(ctx,
		"SELECT id, username, role, COALESCE(oidc_sub,''), disabled, created_at FROM users ORDER BY id ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		var disabled int
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.OIDCSub, &disabled, &u.CreatedAt); err != nil {
			return nil, err
		}
		u.Disabled = disabled != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

func (db *DB) UpdateUserPassword(ctx context.Context, id int64, passwordHash string) error {
	_, err := db.WriteExec(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", passwordHash, id)
	return err
}

func (db *DB) UpdateUser(ctx context.Context, id int64, role string, disabled bool) error {
	d := 0
	if disabled {
		d = 1
	}
	_, err := db.WriteExec(ctx, "UPDATE users SET role = ?, disabled = ? WHERE id = ?", role, d, id)
	return err
}

func (db *DB) DeleteUser(ctx context.Context, id int64) error {
	_, err := db.WriteExec(ctx, "DELETE FROM users WHERE id = ?", id)
	return err
}

// --- Sessions ---

func (db *DB) CreateSession(ctx context.Context, tokenHash []byte, userID, expiresAt int64, ip, ua string) error {
	_, err := db.WriteExec(ctx,
		"INSERT INTO sessions(token_hash, user_id, expires_at, ip, ua) VALUES(?, ?, ?, ?, ?)",
		tokenHash, userID, expiresAt, ip, ua,
	)
	return err
}

func (db *DB) GetSession(ctx context.Context, tokenHash []byte) (userID int64, expiresAt int64, ok bool, err error) {
	err = db.Read.QueryRowContext(ctx,
		"SELECT user_id, expires_at FROM sessions WHERE token_hash = ?",
		tokenHash,
	).Scan(&userID, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	return userID, expiresAt, true, nil
}

func (db *DB) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := db.WriteExec(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}

func (db *DB) DeleteUserSessions(ctx context.Context, userID int64) error {
	_, err := db.WriteExec(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
	return err
}

func (db *DB) PruneExpiredSessions(ctx context.Context, now int64) (int64, error) {
	res, err := db.WriteExec(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- API Tokens ---

func (db *DB) CreateAPIToken(ctx context.Context, userID int64, name string, tokenHash []byte, scopes string) (*APIToken, error) {
	now := time.Now().Unix()
	res, err := db.WriteExec(ctx,
		"INSERT INTO api_tokens(user_id, name, token_hash, scopes, created_at) VALUES(?, ?, ?, ?, ?)",
		userID, name, tokenHash, scopes, now,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &APIToken{ID: id, UserID: userID, Name: name, Scopes: scopes, CreatedAt: now}, nil
}

func (db *DB) LookupAPIToken(ctx context.Context, tokenHash []byte) (*APIToken, error) {
	var t APIToken
	var lastUsed sql.NullInt64
	err := db.Read.QueryRowContext(ctx,
		"SELECT id, user_id, name, scopes, last_used, created_at FROM api_tokens WHERE token_hash = ?",
		tokenHash,
	).Scan(&t.ID, &t.UserID, &t.Name, &t.Scopes, &lastUsed, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if lastUsed.Valid {
		v := lastUsed.Int64
		t.LastUsed = &v
	}
	return &t, nil
}

func (db *DB) TouchAPIToken(ctx context.Context, id int64) {
	_, _ = db.WriteExec(ctx, "UPDATE api_tokens SET last_used = ? WHERE id = ?", time.Now().Unix(), id)
}

func (db *DB) ListAPITokens(ctx context.Context, userID int64) ([]APIToken, error) {
	rows, err := db.Read.QueryContext(ctx,
		"SELECT id, user_id, name, scopes, last_used, created_at FROM api_tokens WHERE user_id = ? ORDER BY created_at DESC",
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		var t APIToken
		var lastUsed sql.NullInt64
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Scopes, &lastUsed, &t.CreatedAt); err != nil {
			return nil, err
		}
		if lastUsed.Valid {
			v := lastUsed.Int64
			t.LastUsed = &v
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (db *DB) DeleteAPIToken(ctx context.Context, id, userID int64) error {
	_, err := db.WriteExec(ctx, "DELETE FROM api_tokens WHERE id = ? AND user_id = ?", id, userID)
	return err
}

// --- Mounts ---

func (db *DB) SaveMount(ctx context.Context, m MountRecord) error {
	rawCfg, err := json.Marshal(m.Config)
	if err != nil {
		return err
	}
	enc, err := db.Encrypt(rawCfg)
	if err != nil {
		return err
	}
	ro, dir := 0, 0
	if m.ReadOnly {
		ro = 1
	}
	if m.Direct {
		dir = 1
	}
	if m.Source == "" {
		m.Source = "db"
	}
	_, err = db.WriteExec(ctx, `
		INSERT INTO mounts(id, name, driver, config_enc, read_only, direct, source, sort)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, driver=excluded.driver, config_enc=excluded.config_enc,
			read_only=excluded.read_only, direct=excluded.direct, sort=excluded.sort
	`, m.ID, m.Name, m.Driver, enc, ro, dir, m.Source, m.Sort)
	return err
}

func (db *DB) ListMounts(ctx context.Context) ([]MountRecord, error) {
	rows, err := db.Read.QueryContext(ctx,
		"SELECT id, name, driver, config_enc, read_only, direct, source, sort FROM mounts ORDER BY sort ASC, name ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MountRecord
	for rows.Next() {
		var m MountRecord
		var enc []byte
		var ro, dir int
		if err := rows.Scan(&m.ID, &m.Name, &m.Driver, &enc, &ro, &dir, &m.Source, &m.Sort); err != nil {
			return nil, err
		}
		plain, err := db.Decrypt(enc)
		if err != nil {
			return nil, err
		}
		m.Config = map[string]string{}
		if err := json.Unmarshal(plain, &m.Config); err != nil {
			return nil, err
		}
		m.ReadOnly = ro != 0
		m.Direct = dir != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

func (db *DB) DeleteMount(ctx context.Context, id string) error {
	_, err := db.WriteExec(ctx, "DELETE FROM mounts WHERE id = ? AND source = 'db'", id)
	return err
}

// --- ACL ---

func (db *DB) ListACL(ctx context.Context) ([]ACLRule, error) {
	rows, err := db.Read.QueryContext(ctx, `
		SELECT a.id, a.user_id, COALESCE(u.username, ''), a.mount_id, a.path_prefix, a.perm
		FROM acl a
		LEFT JOIN users u ON u.id = a.user_id
		ORDER BY a.mount_id ASC, LENGTH(a.path_prefix) DESC, a.id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ACLRule
	for rows.Next() {
		var r ACLRule
		var uid sql.NullInt64
		var perm int
		if err := rows.Scan(&r.ID, &uid, &r.Username, &r.MountID, &r.PathPrefix, &perm); err != nil {
			return nil, err
		}
		if uid.Valid {
			v := uid.Int64
			r.UserID = &v
		}
		r.Perm = uint8(perm)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (db *DB) CreateACL(ctx context.Context, userID *int64, mountID, pathPrefix string, perm uint8) (int64, error) {
	var uid any
	if userID != nil {
		uid = *userID
	}
	res, err := db.WriteExec(ctx,
		"INSERT INTO acl(user_id, mount_id, path_prefix, perm) VALUES(?, ?, ?, ?)",
		uid, mountID, pathPrefix, int(perm),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (db *DB) DeleteACL(ctx context.Context, id int64) error {
	_, err := db.WriteExec(ctx, "DELETE FROM acl WHERE id = ?", id)
	return err
}

// --- Stars & Recents ---

func (db *DB) ListStars(ctx context.Context, userID int64) ([]StarItem, error) {
	rows, err := db.Read.QueryContext(ctx,
		"SELECT mount_id, path, COALESCE(group_name, ''), created_at FROM stars WHERE user_id = ? ORDER BY group_name ASC, created_at DESC LIMIT 2000",
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StarItem
	for rows.Next() {
		var s StarItem
		if err := rows.Scan(&s.MountID, &s.Path, &s.GroupName, &s.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (db *DB) AddStar(ctx context.Context, userID int64, mountID, p, groupName string) error {
	groupName = strings.TrimSpace(groupName)
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if groupName != "" {
			if _, err := tx.ExecContext(ctx,
				"INSERT OR IGNORE INTO star_groups(user_id, name, sort) VALUES(?, ?, 0)",
				userID, groupName,
			); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO stars(user_id, mount_id, path, group_name, created_at) VALUES(?, ?, ?, ?, ?)
			ON CONFLICT(user_id, mount_id, path) DO UPDATE SET group_name = excluded.group_name
		`, userID, mountID, p, groupName, time.Now().Unix())
		return err
	})
}

func (db *DB) UpdateStarGroup(ctx context.Context, userID int64, mountID, p, groupName string) error {
	groupName = strings.TrimSpace(groupName)
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if groupName != "" {
			if _, err := tx.ExecContext(ctx,
				"INSERT OR IGNORE INTO star_groups(user_id, name, sort) VALUES(?, ?, 0)",
				userID, groupName,
			); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx,
			"UPDATE stars SET group_name = ? WHERE user_id = ? AND mount_id = ? AND path = ?",
			groupName, userID, mountID, p,
		)
		return err
	})
}

func (db *DB) RemoveStar(ctx context.Context, userID int64, mountID, p string) error {
	_, err := db.WriteExec(ctx,
		"DELETE FROM stars WHERE user_id = ? AND mount_id = ? AND path = ?",
		userID, mountID, p,
	)
	return err
}

func (db *DB) ListStarGroups(ctx context.Context, userID int64) ([]string, error) {
	rows, err := db.Read.QueryContext(ctx, `
		SELECT name FROM (
			SELECT name, sort FROM star_groups WHERE user_id = ?
			UNION
			SELECT DISTINCT group_name AS name, 0 AS sort FROM stars WHERE user_id = ? AND group_name <> ''
		) ORDER BY sort ASC, name ASC
	`, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func (db *DB) CreateStarGroup(ctx context.Context, userID int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("group name required")
	}
	_, err := db.WriteExec(ctx, "INSERT OR IGNORE INTO star_groups(user_id, name, sort) VALUES(?, ?, 0)", userID, name)
	return err
}

func (db *DB) RenameStarGroup(ctx context.Context, userID int64, from, to string) error {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	if from == "" || to == "" {
		return errors.New("group names required")
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO star_groups(user_id, name, sort) VALUES(?, ?, 0)", userID, to); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE stars SET group_name = ? WHERE user_id = ? AND group_name = ?", to, userID, from); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM star_groups WHERE user_id = ? AND name = ?", userID, from)
		return err
	})
}

func (db *DB) DeleteStarGroup(ctx context.Context, userID int64, name string) error {
	name = strings.TrimSpace(name)
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE stars SET group_name = '' WHERE user_id = ? AND group_name = ?", userID, name); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM star_groups WHERE user_id = ? AND name = ?", userID, name)
		return err
	})
}

func (db *DB) TouchRecent(ctx context.Context, userID int64, mountID, p string) {
	now := time.Now().Unix()
	_, _ = db.WriteExec(ctx,
		"INSERT OR REPLACE INTO recents(user_id, mount_id, path, ts) VALUES(?, ?, ?, ?)",
		userID, mountID, p, now,
	)
	_, _ = db.WriteExec(ctx, `
		DELETE FROM recents WHERE user_id = ? AND rowid NOT IN (
			SELECT rowid FROM recents WHERE user_id = ? ORDER BY ts DESC LIMIT 100
		)
	`, userID, userID)
}

func (db *DB) ListRecents(ctx context.Context, userID int64, limit int) ([]RecentItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := db.Read.QueryContext(ctx,
		"SELECT mount_id, path, ts FROM recents WHERE user_id = ? ORDER BY ts DESC LIMIT ?",
		userID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RecentItem
	for rows.Next() {
		var r RecentItem
		if err := rows.Scan(&r.MountID, &r.Path, &r.TS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Settings & Audit ---

func (db *DB) GetAllSettings(ctx context.Context) (map[string]string, error) {
	rows, err := db.Read.QueryContext(ctx, "SELECT key, value FROM settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		m[k] = v
	}
	return m, rows.Err()
}

func (db *DB) SetSetting(ctx context.Context, key, value string) error {
	_, err := db.WriteExec(ctx,
		"INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",
		key, value,
	)
	return err
}

func (db *DB) RecordAudit(ctx context.Context, userID *int64, ip, action, target string) {
	var uid any
	if userID != nil {
		uid = *userID
	}
	_, _ = db.WriteExec(ctx,
		"INSERT INTO audit(ts, user_id, ip, action, target) VALUES(?, ?, ?, ?, ?)",
		time.Now().Unix(), uid, ip, action, target,
	)
}

type AuditListOpts struct {
	BeforeID int64
	Action   string // optional prefix, e.g. "auth.", "share.", "admin."
	Query    string // optional substring on action, target, ip, username
	Limit    int
}

func (db *DB) ListAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	entries, _, _, err := db.ListAuditPaged(ctx, AuditListOpts{Limit: limit})
	return entries, err
}

func (db *DB) ListAuditPaged(ctx context.Context, opts AuditListOpts) ([]AuditEntry, int64, bool, error) {
	limit := opts.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `
		SELECT a.id, a.ts, a.user_id, COALESCE(u.username, ''), a.ip, a.action, a.target
		FROM audit a
		LEFT JOIN users u ON u.id = a.user_id
		WHERE 1=1
	`
	var args []any
	if opts.BeforeID > 0 {
		q += " AND a.id < ?"
		args = append(args, opts.BeforeID)
	}
	if act := strings.TrimSpace(opts.Action); act != "" {
		q += " AND a.action LIKE ?"
		args = append(args, act+"%")
	}
	if kw := strings.TrimSpace(opts.Query); kw != "" {
		like := "%" + kw + "%"
		q += " AND (a.action LIKE ? OR a.target LIKE ? OR a.ip LIKE ? OR COALESCE(u.username, '') LIKE ?)"
		args = append(args, like, like, like, like)
	}
	q += " ORDER BY a.id DESC LIMIT ?"
	args = append(args, limit+1)

	rows, err := db.Read.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var uid sql.NullInt64
		if err := rows.Scan(&e.ID, &e.TS, &uid, &e.Username, &e.IP, &e.Action, &e.Target); err != nil {
			return nil, 0, false, err
		}
		if uid.Valid {
			v := uid.Int64
			e.UserID = &v
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	var nextCursor int64
	if len(out) > 0 {
		nextCursor = out[len(out)-1].ID
	}
	return out, nextCursor, hasMore, nil
}

// PruneAudit keeps the audit table bounded by age (days) and max row count so long-running servers stay lean.
func (db *DB) PruneAudit(ctx context.Context, maxAgeDays int, maxRows int) (int64, error) {
	var total int64
	if maxAgeDays > 0 {
		cutoff := time.Now().Add(-time.Duration(maxAgeDays) * 24 * time.Hour).Unix()
		if res, err := db.WriteExec(ctx, "DELETE FROM audit WHERE ts < ?", cutoff); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				total += n
			}
		}
	}
	if maxRows > 0 {
		var thresholdID int64
		err := db.Read.QueryRowContext(ctx,
			"SELECT id FROM audit ORDER BY id DESC LIMIT 1 OFFSET ?",
			maxRows-1,
		).Scan(&thresholdID)
		if err == nil && thresholdID > 0 {
			if res, err := db.WriteExec(ctx, "DELETE FROM audit WHERE id < ?", thresholdID); err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					total += n
				}
			}
		}
	}
	return total, nil
}
