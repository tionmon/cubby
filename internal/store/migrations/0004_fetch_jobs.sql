-- Dedicated URL Fetch Center: one-shot & recurring jobs with schedule, hash probe, retry, custom filename, and encrypted per-job proxy

CREATE TABLE IF NOT EXISTS fetch_jobs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL,
  mount_id TEXT NOT NULL,
  dir TEXT NOT NULL DEFAULT '',
  filename TEXT NOT NULL DEFAULT '',
  mode TEXT NOT NULL DEFAULT 'once',          -- 'once' | 'recurring'
  enabled INTEGER NOT NULL DEFAULT 1,
  schedule_kind TEXT NOT NULL DEFAULT 'interval', -- 'interval' | 'cron'
  interval_sec INTEGER NOT NULL DEFAULT 3600,
  cron_expr TEXT NOT NULL DEFAULT '',
  detect_mode TEXT NOT NULL DEFAULT 'hash',   -- 'hash' | 'always'
  max_retries INTEGER NOT NULL DEFAULT 3,
  retry_delay_sec INTEGER NOT NULL DEFAULT 10,
  proxy_url_enc TEXT NOT NULL DEFAULT '',
  last_status TEXT NOT NULL DEFAULT '',       -- '' | 'running' | 'success' | 'unchanged' | 'error'
  last_error TEXT NOT NULL DEFAULT '',
  last_sha256 TEXT NOT NULL DEFAULT '',
  last_etag TEXT NOT NULL DEFAULT '',
  last_modified TEXT NOT NULL DEFAULT '',
  last_size INTEGER NOT NULL DEFAULT 0,
  last_path TEXT NOT NULL DEFAULT '',
  last_run_at INTEGER NOT NULL DEFAULT 0,
  next_run_at INTEGER NOT NULL DEFAULT 0,
  run_count INTEGER NOT NULL DEFAULT 0,
  fail_count INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_fetch_jobs_sched ON fetch_jobs(mode, enabled, next_run_at);
CREATE INDEX IF NOT EXISTS idx_fetch_jobs_user ON fetch_jobs(user_id, mode, updated_at DESC);

CREATE TABLE IF NOT EXISTS fetch_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id INTEGER REFERENCES fetch_jobs(id) ON DELETE CASCADE,
  user_id INTEGER NOT NULL,
  url TEXT NOT NULL,
  mount_id TEXT NOT NULL,
  path TEXT NOT NULL DEFAULT '',
  filename TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,                       -- 'running' | 'success' | 'unchanged' | 'error'
  attempts INTEGER NOT NULL DEFAULT 1,
  size INTEGER NOT NULL DEFAULT 0,
  sha256 TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_fetch_runs_job ON fetch_runs(job_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_fetch_runs_user ON fetch_runs(user_id, id DESC);
