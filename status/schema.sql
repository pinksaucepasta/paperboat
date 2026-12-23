-- D1 schema. Free tier: 100k rows written a day, so a probe writes one row a minute (all its results in one JSON value).
-- reports: one row per vantage point and minute bucket; ts is the unrounded receipt time (freshness), probe_ts the signed time (replay guard).
CREATE TABLE IF NOT EXISTS reports (
  vantage TEXT NOT NULL, bucket INTEGER NOT NULL, ts INTEGER NOT NULL, probe_ts INTEGER NOT NULL DEFAULT 0, net_ok INTEGER NOT NULL,
  build TEXT NOT NULL DEFAULT '', results TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (vantage, bucket));
CREATE INDEX IF NOT EXISTS reports_probe_ts ON reports (vantage, probe_ts); -- the replay lookup on every probe post
CREATE TABLE IF NOT EXISTS unit_state (unit TEXT PRIMARY KEY, state TEXT NOT NULL, since INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS uptime_day (
  component TEXT NOT NULL, day TEXT NOT NULL, up INTEGER NOT NULL DEFAULT 0, degraded INTEGER NOT NULL DEFAULT 0,
  down INTEGER NOT NULL DEFAULT 0, delayed INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (component, day));
CREATE INDEX IF NOT EXISTS uptime_day_day ON uptime_day (day); -- today's rows are read every minute (an update of the counters does not write it)
CREATE TABLE IF NOT EXISTS incidents (
  id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT NOT NULL, components TEXT NOT NULL,
  created INTEGER NOT NULL, updated INTEGER NOT NULL, resolved INTEGER,
  impact TEXT NOT NULL DEFAULT 'minor'); -- none | minor | major | critical: set by the operator (the public API's impact)
CREATE TABLE IF NOT EXISTS incident_updates (
  id TEXT PRIMARY KEY, incident_id TEXT NOT NULL, status TEXT NOT NULL, body TEXT NOT NULL, ts INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS incident_updates_incident ON incident_updates (incident_id, ts);
CREATE TABLE IF NOT EXISTS maintenance (
  id TEXT PRIMARY KEY, title TEXT NOT NULL, body TEXT NOT NULL DEFAULT '', components TEXT NOT NULL,
  starts INTEGER NOT NULL, ends INTEGER NOT NULL, created INTEGER NOT NULL);
-- snapshot: at is the last evaluation time; built is when the build started, so an older read can never overwrite a newer one.
CREATE TABLE IF NOT EXISTS snapshot (id INTEGER PRIMARY KEY CHECK (id = 1), at INTEGER NOT NULL, built INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS subscribers (
  email TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, confirmed INTEGER NOT NULL DEFAULT 0,
  created INTEGER NOT NULL, last_mail INTEGER NOT NULL DEFAULT 0);
-- webhook subscribers: confirmed by an answered challenge before they are stored; secret signs every delivery; token removes the subscription.
CREATE TABLE IF NOT EXISTS webhooks (
  id TEXT PRIMARY KEY, url TEXT NOT NULL UNIQUE, secret TEXT NOT NULL, token TEXT NOT NULL UNIQUE,
  created INTEGER NOT NULL, abandoned INTEGER NOT NULL DEFAULT 0);
-- deliveries still owed: one row per (event, webhook), retried with backoff by the cron until delivered or given up.
CREATE TABLE IF NOT EXISTS webhook_queue (
  id TEXT PRIMARY KEY, webhook_id TEXT NOT NULL, body TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, next_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS webhook_queue_next ON webhook_queue (next_at);
-- mails still owed for an incident update: one row per (update, subscriber), sent and retried by the cron (lib/mail.ts).
CREATE TABLE IF NOT EXISTS mail_queue (
  update_id TEXT NOT NULL, token TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, queued INTEGER NOT NULL, next_at INTEGER NOT NULL,
  PRIMARY KEY (update_id, token));
CREATE INDEX IF NOT EXISTS mail_queue_next ON mail_queue (next_at);
-- alerts: canary alert and recovery lines posted by the probe devices (signed like a report), kept bounded (newest 1000, 30 days) for the pull endpoint;
-- (vantage, id) is the dedup key: a line is stored once however often it is posted. The Worker writes its own opened and solved problems here too (vantage 'status').
CREATE TABLE IF NOT EXISTS alerts (
  seq INTEGER PRIMARY KEY AUTOINCREMENT, vantage TEXT NOT NULL, id TEXT NOT NULL, kind TEXT NOT NULL, step TEXT NOT NULL, text TEXT NOT NULL,
  at TEXT NOT NULL, received INTEGER NOT NULL, UNIQUE (vantage, id));
CREATE INDEX IF NOT EXISTS alerts_received ON alerts (vantage, received);
-- sources: the latest state of everything that reports to us (lib/hub.ts): one row each, replaced, never a history.
CREATE TABLE IF NOT EXISTS sources (id TEXT PRIMARY KEY, seen INTEGER NOT NULL, state TEXT NOT NULL DEFAULT '{}');
-- problems: one row while it is open (shown = 0 until it has lasted long enough), kept 14 days after it ended. mailed: 0 no, 1 in a morning mail, 2 at once.
CREATE TABLE IF NOT EXISTS problems (
  seq INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL, source TEXT NOT NULL, title TEXT NOT NULL, detail TEXT NOT NULL, link TEXT NOT NULL DEFAULT '',
  level TEXT NOT NULL, since INTEGER NOT NULL, ended INTEGER, shown INTEGER NOT NULL DEFAULT 0, mailed INTEGER NOT NULL DEFAULT 0, muted INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS problems_open ON problems (key) WHERE ended IS NULL;
CREATE INDEX IF NOT EXISTS problems_ended ON problems (ended);
