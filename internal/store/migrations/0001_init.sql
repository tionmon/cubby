-- 0001_init.sql: Cubby initial schema

CREATE TABLE IF NOT EXISTS users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  username TEXT UNIQUE NOT NULL COLLATE NOCASE,
  password_hash TEXT,
  role TEXT NOT NULL CHECK(role IN ('admin', 'user')),
  oidc_sub TEXT UNIQUE,
  disabled INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
  token_hash BLOB PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at INTEGER NOT NULL,
  ip TEXT NOT NULL DEFAULT '',
  ua TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_exp ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS api_tokens (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL DEFAULT '',
  token_hash BLOB UNIQUE NOT NULL,
  scopes TEXT NOT NULL DEFAULT '',
  last_used INTEGER,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_api_tokens_user ON api_tokens(user_id);

CREATE TABLE IF NOT EXISTS mounts (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  driver TEXT NOT NULL CHECK(driver IN ('local', 's3', 'webdav')),
  config_enc BLOB NOT NULL,
  read_only INTEGER NOT NULL DEFAULT 0,
  direct INTEGER NOT NULL DEFAULT 0,
  source TEXT NOT NULL DEFAULT 'db',
  sort INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS acl (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
  mount_id TEXT NOT NULL,
  path_prefix TEXT NOT NULL,
  perm INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_acl_lookup ON acl(mount_id, user_id);

CREATE TABLE IF NOT EXISTS shares (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK(kind IN ('code', 'link', 'dropzone')),
  code TEXT UNIQUE,
  slug TEXT UNIQUE,
  owner_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
  title TEXT NOT NULL DEFAULT '',
  text_content TEXT NOT NULL DEFAULT '',
  mount_id TEXT NOT NULL DEFAULT '',
  path TEXT NOT NULL DEFAULT '',
  password_hash TEXT NOT NULL DEFAULT '',
  expires_at INTEGER,
  max_downloads INTEGER,
  downloads INTEGER NOT NULL DEFAULT 0,
  max_file_size INTEGER,
  max_total_size INTEGER,
  total_uploaded INTEGER NOT NULL DEFAULT 0,
  minimal INTEGER NOT NULL DEFAULT 1,
  revoked INTEGER NOT NULL DEFAULT 0,
  created_ip TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_shares_owner ON shares(owner_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_shares_exp ON shares(expires_at);

CREATE TABLE IF NOT EXISTS share_items (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL,
  name TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0,
  mime TEXT NOT NULL DEFAULT '',
  managed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_share_items_share ON share_items(share_id);

CREATE TABLE IF NOT EXISTS inbox (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  source TEXT NOT NULL CHECK(source IN ('dropzone', 'localsend', 'guest')),
  share_id TEXT NOT NULL DEFAULT '',
  sender TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0,
  mime TEXT NOT NULL DEFAULT '',
  owner_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
  read INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_inbox_owner ON inbox(owner_id, created_at DESC);

CREATE TABLE IF NOT EXISTS memos (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  uid TEXT UNIQUE NOT NULL,
  creator_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  content TEXT NOT NULL,
  visibility TEXT NOT NULL CHECK(visibility IN ('private', 'protected', 'public')),
  pinned INTEGER NOT NULL DEFAULT 0,
  archived INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memos_feed ON memos(archived, pinned DESC, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_memos_creator ON memos(creator_id, created_at DESC);

CREATE TABLE IF NOT EXISTS memo_tags (
  memo_id INTEGER NOT NULL REFERENCES memos(id) ON DELETE CASCADE,
  tag TEXT NOT NULL,
  PRIMARY KEY (memo_id, tag)
);
CREATE INDEX IF NOT EXISTS idx_memo_tags_tag ON memo_tags(tag);

CREATE TABLE IF NOT EXISTS memo_attachments (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  memo_id INTEGER NOT NULL REFERENCES memos(id) ON DELETE CASCADE,
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL,
  name TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0,
  mime TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_memo_att_memo ON memo_attachments(memo_id);

CREATE VIRTUAL TABLE IF NOT EXISTS memo_fts USING fts5(
  content,
  content='memos',
  content_rowid='id',
  tokenize='trigram'
);

CREATE TRIGGER IF NOT EXISTS memos_ai AFTER INSERT ON memos BEGIN
  INSERT INTO memo_fts(rowid, content) VALUES (new.id, new.content);
END;

CREATE TRIGGER IF NOT EXISTS memos_ad AFTER DELETE ON memos BEGIN
  INSERT INTO memo_fts(memo_fts, rowid, content) VALUES ('delete', old.id, old.content);
END;

CREATE TRIGGER IF NOT EXISTS memos_au AFTER UPDATE ON memos BEGIN
  INSERT INTO memo_fts(memo_fts, rowid, content) VALUES ('delete', old.id, old.content);
  INSERT INTO memo_fts(rowid, content) VALUES (new.id, new.content);
END;

CREATE TABLE IF NOT EXISTS stars (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL,
  created_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (user_id, mount_id, path)
);

CREATE TABLE IF NOT EXISTS recents (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL,
  ts INTEGER NOT NULL,
  PRIMARY KEY (user_id, mount_id, path)
);
CREATE INDEX IF NOT EXISTS idx_recents_ts ON recents(user_id, ts DESC);

CREATE TABLE IF NOT EXISTS audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  user_id INTEGER,
  ip TEXT NOT NULL DEFAULT '',
  action TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit(ts DESC);

CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
