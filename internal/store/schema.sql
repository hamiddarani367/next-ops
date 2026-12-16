-- Run once against your nextops database:
--   psql -U postgres -d nextops -f internal/store/schema.sql

CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS investigations (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    -- Trigger
    source              TEXT NOT NULL,
    trigger_id          TEXT,
    group_key           TEXT,

    -- Alert context
    alert_count         INTEGER,
    alert_fingerprints  TEXT[],
    alertnames          TEXT[],
    domain              TEXT,
    env                 TEXT,
    namespaces          TEXT[],
    services            TEXT[],

    -- Agent
    worker_name         TEXT,
    language            TEXT,
    status              TEXT NOT NULL,
    confidence          TEXT,

    -- Report
    summary             TEXT,
    findings_json       JSONB,
    root_cause          TEXT,
    open_questions      TEXT[],
    raw_report          TEXT NOT NULL,

    -- Timing
    started_at          TIMESTAMPTZ NOT NULL,
    completed_at        TIMESTAMPTZ,
    duration_ms         INTEGER
);

CREATE INDEX IF NOT EXISTS idx_inv_started_at   ON investigations(started_at DESC);
CREATE INDEX IF NOT EXISTS idx_inv_domain_env   ON investigations(domain, env);
CREATE INDEX IF NOT EXISTS idx_inv_status       ON investigations(status);
CREATE INDEX IF NOT EXISTS idx_inv_confidence   ON investigations(confidence);
CREATE INDEX IF NOT EXISTS idx_inv_worker       ON investigations(worker_name);