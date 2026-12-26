-- 0002_star_groups.sql: Add collapsible star groups support

ALTER TABLE stars ADD COLUMN group_name TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS star_groups (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  sort INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (user_id, name)
);
