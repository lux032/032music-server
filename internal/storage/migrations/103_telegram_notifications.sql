-- Telegram Bot new-music library ingest notifications settings and durable outbox.
CREATE TABLE IF NOT EXISTS telegram_notification_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    bot_token TEXT NOT NULL DEFAULT '',
    chat_id TEXT NOT NULL DEFAULT '',
    message_thread_id INTEGER CHECK (message_thread_id IS NULL OR message_thread_id > 0),
    api_base_url TEXT NOT NULL DEFAULT '',
    batch_collapse_threshold INTEGER NOT NULL DEFAULT 5 CHECK (batch_collapse_threshold >= 1 AND batch_collapse_threshold <= 50),
    cooldown_until TEXT NOT NULL DEFAULT '',
    last_sent_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    last_error_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

INSERT INTO telegram_notification_settings(id) VALUES (1) ON CONFLICT(id) DO NOTHING;

CREATE TABLE IF NOT EXISTS telegram_notification_outbox (
    id INTEGER PRIMARY KEY,
    scan_job_id INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL CHECK (kind IN ('album', 'summary')),
    album_id INTEGER,
    message_text TEXT NOT NULL CHECK (length(message_text) > 0),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'failed')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_telegram_outbox_due ON telegram_notification_outbox(status, next_attempt_at, id);
