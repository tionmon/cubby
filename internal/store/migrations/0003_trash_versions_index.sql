-- Soft Trash, Lightweight File/Memo Version History, and Full-Disk FTS5 File Metadata Index

CREATE TABLE IF NOT EXISTS trash_items (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER,
  mount_id TEXT NOT NULL,
  orig_path TEXT NOT NULL,
  name TEXT NOT NULL,
  is_dir INTEGER NOT NULL DEFAULT 0,
  size INTEGER NOT NULL DEFAULT 0,
  mime TEXT NOT NULL DEFAULT '',
  trash_key TEXT NOT NULL,
  deleted_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_trash_user_deleted ON trash_items(user_id, deleted_at DESC);
CREATE INDEX IF NOT EXISTS idx_trash_expires ON trash_items(expires_at);

CREATE TABLE IF NOT EXISTS file_versions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL,
  user_id INTEGER,
  size INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_file_versions_lookup ON file_versions(mount_id, path, id DESC);

CREATE TABLE IF NOT EXISTS memo_versions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  memo_id INTEGER NOT NULL REFERENCES memos(id) ON DELETE CASCADE,
  content TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memo_versions_memo ON memo_versions(memo_id, id DESC);

CREATE TABLE IF NOT EXISTS file_index (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL,
  name TEXT NOT NULL,
  is_dir INTEGER NOT NULL DEFAULT 0,
  size INTEGER NOT NULL DEFAULT 0,
  mime TEXT NOT NULL DEFAULT '',
  mod_time INTEGER NOT NULL DEFAULT 0,
  indexed_at INTEGER NOT NULL DEFAULT 0,
  UNIQUE(mount_id, path)
);
CREATE INDEX IF NOT EXISTS idx_file_index_mount ON file_index(mount_id, indexed_at);

CREATE VIRTUAL TABLE IF NOT EXISTS file_index_fts USING fts5(
  name,
  path,
  content='file_index',
  content_rowid='id',
  tokenize='trigram'
);

CREATE TRIGGER IF NOT EXISTS file_index_ai AFTER INSERT ON file_index BEGIN
  INSERT INTO file_index_fts(rowid, name, path) VALUES (new.id, new.name, new.path);
END;

CREATE TRIGGER IF NOT EXISTS file_index_ad AFTER DELETE ON file_index BEGIN
  INSERT INTO file_index_fts(file_index_fts, rowid, name, path) VALUES ('delete', old.id, old.name, old.path);
END;

CREATE TRIGGER IF NOT EXISTS file_index_au AFTER UPDATE ON file_index BEGIN
  INSERT INTO file_index_fts(file_index_fts, rowid, name, path) VALUES ('delete', old.id, old.name, old.path);
  INSERT INTO file_index_fts(rowid, name, path) VALUES (new.id, new.name, new.path);
END;
