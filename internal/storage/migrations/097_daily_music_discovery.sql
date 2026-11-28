-- Daily Music Discovery tables (strictly zero user defaults) and RG-optional acquisition support.

CREATE TABLE daily_discovery_settings (
 id INTEGER PRIMARY KEY CHECK(id=1),
 enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0,1)),
 lb_username TEXT NOT NULL DEFAULT '',
 lb_server_url TEXT NOT NULL DEFAULT '',
 musicbutler_feed_url TEXT NOT NULL DEFAULT '',
 schedule_hour_utc INTEGER NOT NULL DEFAULT -1 CHECK(schedule_hour_utc BETWEEN -1 AND 23),
 daily_quota INTEGER NOT NULL DEFAULT 0 CHECK(daily_quota BETWEEN 0 AND 20),
 last_run_at TEXT,
 last_status TEXT NOT NULL DEFAULT '',
 last_gaps_json TEXT NOT NULL DEFAULT '[]',
 updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
) STRICT;
INSERT INTO daily_discovery_settings(id) VALUES(1);

CREATE TABLE daily_discovery_artist_aliases (
 id INTEGER PRIMARY KEY,
 group_id INTEGER NOT NULL,
 artist_name TEXT NOT NULL CHECK(length(trim(artist_name)) > 0),
 normalized_name TEXT NOT NULL CHECK(length(trim(normalized_name)) > 0),
 UNIQUE(group_id, normalized_name)
) STRICT;
CREATE INDEX idx_dd_aliases_group ON daily_discovery_artist_aliases(group_id);
CREATE INDEX idx_dd_aliases_norm ON daily_discovery_artist_aliases(normalized_name);

CREATE TABLE daily_discovery_runs (
 id INTEGER PRIMARY KEY,
 run_date TEXT NOT NULL,
 trigger_kind TEXT NOT NULL CHECK(trigger_kind IN ('scheduled','manual','more')),
 status TEXT NOT NULL CHECK(status IN ('running','completed','partial','failed')),
 new_count INTEGER NOT NULL DEFAULT 0,
 gaps_json TEXT NOT NULL DEFAULT '[]',
 error_message TEXT NOT NULL DEFAULT '',
 started_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 finished_at TEXT
) STRICT;
CREATE INDEX idx_dd_runs_started ON daily_discovery_runs(started_at DESC, id DESC);

CREATE TABLE daily_discovery_editions (
 id INTEGER PRIMARY KEY,
 edition_date TEXT NOT NULL UNIQUE,
 gaps_json TEXT NOT NULL DEFAULT '[]',
 created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
) STRICT;

CREATE TABLE daily_discovery_items (
 id INTEGER PRIMARY KEY,
 edition_id INTEGER NOT NULL REFERENCES daily_discovery_editions(id) ON DELETE CASCADE,
 lane TEXT NOT NULL CHECK(lane IN ('new_release','backlog','explore')),
 release_key TEXT NOT NULL,
 external_id TEXT NOT NULL DEFAULT '',
 artist TEXT NOT NULL,
 canonical_artist TEXT NOT NULL DEFAULT '',
 title TEXT NOT NULL,
 release_type TEXT NOT NULL DEFAULT 'Release',
 release_date TEXT NOT NULL DEFAULT '',
 cover_url TEXT NOT NULL DEFAULT '',
 cover_ext TEXT NOT NULL DEFAULT '',
 listen_links_json TEXT NOT NULL DEFAULT '[]',
 reason TEXT NOT NULL DEFAULT '',
 badges_json TEXT NOT NULL DEFAULT '[]',
 play_count INTEGER NOT NULL DEFAULT 0,
 new_track_count INTEGER NOT NULL DEFAULT 0,
 excluded_single_count INTEGER NOT NULL DEFAULT 0,
 local_owned INTEGER NOT NULL DEFAULT 0 CHECK(local_owned IN (0,1)),
 status TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','listened','ignored','acquired')),
 created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
) STRICT;
CREATE INDEX idx_dd_items_edition_status ON daily_discovery_items(edition_id, status, id);
CREATE INDEX idx_dd_items_release_key ON daily_discovery_items(release_key);
CREATE INDEX idx_dd_items_status ON daily_discovery_items(status, id DESC);

CREATE TABLE daily_discovery_seen_releases (
 release_key TEXT PRIMARY KEY,
 artist TEXT NOT NULL,
 canonical_artist TEXT NOT NULL DEFAULT '',
 title TEXT NOT NULL,
 release_type TEXT NOT NULL DEFAULT '',
 release_date TEXT NOT NULL DEFAULT '',
 external_id TEXT NOT NULL DEFAULT '',
 disposition TEXT NOT NULL CHECK(disposition IN ('reported','listened','ignored','acquired','skipped_old')),
 note TEXT NOT NULL DEFAULT '',
 first_seen_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
) STRICT;
CREATE INDEX idx_dd_seen_ext ON daily_discovery_seen_releases(external_id) WHERE external_id <> '';
CREATE INDEX idx_dd_seen_artist ON daily_discovery_seen_releases(canonical_artist, release_type);

CREATE TABLE daily_discovery_watchlist (
 id INTEGER PRIMARY KEY,
 release_key TEXT NOT NULL UNIQUE,
 artist TEXT NOT NULL,
 canonical_artist TEXT NOT NULL DEFAULT '',
 title TEXT NOT NULL,
 release_type TEXT NOT NULL DEFAULT 'Album',
 release_date TEXT NOT NULL,
 source TEXT NOT NULL DEFAULT 'manual' CHECK(source IN ('auto','manual')),
 external_id TEXT NOT NULL DEFAULT '',
 cover_url TEXT NOT NULL DEFAULT '',
 listen_links_json TEXT NOT NULL DEFAULT '[]',
 excluded_singles_json TEXT NOT NULL DEFAULT '[]',
 note TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','reported','listened','dismissed')),
 created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
) STRICT;
CREATE INDEX idx_dd_watchlist_status_date ON daily_discovery_watchlist(status, release_date);

CREATE TABLE daily_discovery_artist_checks (
 canonical_artist TEXT PRIMARY KEY,
 artist_name TEXT NOT NULL DEFAULT '',
 last_checked_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 last_play_count INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX idx_dd_artist_checks_time ON daily_discovery_artist_checks(last_checked_at);

-- Extend acquisition_searches and acquisition_tasks for optional RGID (daily discovery targets + DOWNLOADED state).
CREATE TABLE acquisition_searches_new (
 id TEXT PRIMARY KEY,
 target_kind TEXT NOT NULL DEFAULT 'rg' CHECK(target_kind IN ('rg','daily')),
 target_key TEXT NOT NULL DEFAULT '',
 rgid TEXT NOT NULL DEFAULT '',
 indexer TEXT NOT NULL,
 query TEXT NOT NULL,
 query_key TEXT NOT NULL,
 result_count INTEGER NOT NULL,
 created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 CHECK((target_kind='rg' AND rgid<>'') OR (target_kind='daily' AND rgid='' AND target_key LIKE 'daily:%'))
) STRICT;
INSERT INTO acquisition_searches_new(id,target_kind,target_key,rgid,indexer,query,query_key,result_count,created_at)
 SELECT id,'rg',CASE WHEN rgid<>'' THEN 'rg:'||rgid ELSE '' END,rgid,indexer,query,query_key,result_count,created_at
 FROM acquisition_searches;
DROP TABLE acquisition_searches;
ALTER TABLE acquisition_searches_new RENAME TO acquisition_searches;
CREATE INDEX idx_acq_search_key ON acquisition_searches(indexer, query_key, created_at);
CREATE INDEX idx_acquisition_searches_rgid ON acquisition_searches(rgid);
CREATE INDEX idx_acq_search_target_key ON acquisition_searches(target_key, indexer, query_key, created_at);

CREATE TABLE acquisition_tasks_new (
 id INTEGER PRIMARY KEY,
 public_id TEXT NOT NULL UNIQUE CHECK(length(public_id)=36 AND public_id=lower(public_id) AND substr(public_id,9,1)='-' AND substr(public_id,14,1)='-' AND substr(public_id,19,1)='-' AND substr(public_id,24,1)='-' AND length(replace(public_id,'-',''))=32 AND replace(public_id,'-','') NOT GLOB '*[^0-9a-f]*'),
 idempotency_key TEXT NOT NULL UNIQUE,
 target_kind TEXT NOT NULL DEFAULT 'rg' CHECK(target_kind IN ('rg','daily')),
 target_key TEXT NOT NULL DEFAULT '',
 rgid TEXT CHECK(rgid IS NULL OR (length(rgid)=36 AND rgid=lower(rgid) AND substr(rgid,9,1)='-' AND substr(rgid,14,1)='-' AND substr(rgid,19,1)='-' AND substr(rgid,24,1)='-' AND length(replace(rgid,'-',''))=32 AND replace(rgid,'-','') NOT GLOB '*[^0-9a-f]*')),
 daily_item_id INTEGER REFERENCES daily_discovery_items(id) ON DELETE SET NULL,
 title TEXT NOT NULL,
 artist TEXT NOT NULL,
 kind TEXT NOT NULL,
 torrent_title TEXT NOT NULL,
 torrent_size INTEGER NOT NULL DEFAULT 0,
 info_hash TEXT CHECK(info_hash IS NULL OR (length(info_hash)=40 AND info_hash NOT GLOB '*[^0-9a-f]*')),
 download_ref TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL CHECK(state IN ('QB_SUBMITTING','DOWNLOADING','AWAITING_LIBRARY','IN_LIBRARY','DOWNLOADED','ATTENTION','CANCELLED')),
 attention_reason TEXT NOT NULL DEFAULT '' CHECK(attention_reason IN ('','qb_unreachable','qb_auth','qb_rejected','qb_missing','torrent_unavailable','library_timeout','rg_conflict','preexisting_only','no_rg_files','rule_suppressed')),
 attention_detail TEXT NOT NULL DEFAULT '',
 submit_attempts INTEGER NOT NULL DEFAULT 0,
 add_outcome TEXT NOT NULL DEFAULT '' CHECK(add_outcome IN ('','ok','rejected','unknown')),
 next_check_at TEXT,
 qb_seen_at TEXT,
 qb_missing_since TEXT,
 download_completed_at TEXT,
 add_unknown_since TEXT,
 qb_unreachable_since TEXT,
 created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
 finished_at TEXT,
 version INTEGER NOT NULL DEFAULT 0,
 CHECK((target_kind='rg' AND rgid IS NOT NULL AND (target_key='' OR target_key='rg:'||rgid)) OR (target_kind='daily' AND rgid IS NULL AND target_key LIKE 'daily:%')),
 CHECK((target_kind='rg' AND state <> 'DOWNLOADED') OR (target_kind='daily' AND state NOT IN ('AWAITING_LIBRARY','IN_LIBRARY')))
) STRICT;
INSERT INTO acquisition_tasks_new(id,public_id,idempotency_key,target_kind,target_key,rgid,daily_item_id,title,artist,kind,torrent_title,torrent_size,info_hash,download_ref,state,attention_reason,attention_detail,submit_attempts,add_outcome,next_check_at,qb_seen_at,qb_missing_since,download_completed_at,add_unknown_since,qb_unreachable_since,created_at,updated_at,finished_at,version)
 SELECT id,public_id,idempotency_key,'rg','rg:'||rgid,rgid,NULL,title,artist,kind,torrent_title,torrent_size,info_hash,download_ref,state,attention_reason,attention_detail,submit_attempts,add_outcome,next_check_at,qb_seen_at,qb_missing_since,download_completed_at,add_unknown_since,qb_unreachable_since,created_at,updated_at,finished_at,version
 FROM acquisition_tasks;
DROP TABLE acquisition_tasks;
ALTER TABLE acquisition_tasks_new RENAME TO acquisition_tasks;
CREATE UNIQUE INDEX idx_acq_active_rg ON acquisition_tasks(rgid)
 WHERE rgid IS NOT NULL AND state IN ('QB_SUBMITTING','DOWNLOADING','AWAITING_LIBRARY','ATTENTION');
CREATE UNIQUE INDEX idx_acq_active_target ON acquisition_tasks(target_key)
 WHERE target_key <> '' AND state IN ('QB_SUBMITTING','DOWNLOADING','AWAITING_LIBRARY','ATTENTION');
CREATE UNIQUE INDEX idx_acq_active_hash ON acquisition_tasks(info_hash)
 WHERE info_hash IS NOT NULL AND state IN ('QB_SUBMITTING','DOWNLOADING','AWAITING_LIBRARY','ATTENTION');
CREATE INDEX idx_acq_state ON acquisition_tasks(state, next_check_at);
CREATE INDEX idx_acquisition_tasks_rgid ON acquisition_tasks(rgid);
