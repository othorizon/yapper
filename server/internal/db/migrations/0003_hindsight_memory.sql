-- 0003_hindsight_memory.sql: Hindsight memory (personal + project banks), two-tier auto-vocab, daily reports, and background job metering.

-- 1. Extend voice_assets: personal memory state, app identity, project membership & soft-delete tombstones.
--    project_id NULL = Unassigned (only the speaker sees it). project_* tracks the take's way into the project bank.
ALTER TABLE voice_assets
    ADD COLUMN IF NOT EXISTS app_name               TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS app_bundle             TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS project_id             TEXT REFERENCES projects(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS personal_memory_status TEXT NOT NULL DEFAULT 'pending'
        CHECK (personal_memory_status IN ('pending', 'processing', 'indexed', 'skipped', 'deleted', 'failed')),
    ADD COLUMN IF NOT EXISTS personal_doc_id        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS project_memory_status  TEXT NOT NULL DEFAULT 'unassigned'
        CHECK (project_memory_status IN ('unassigned', 'pending', 'processing', 'included', 'filtered_non_work', 'failed')),
    ADD COLUMN IF NOT EXISTS project_summary        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS project_doc_id         TEXT NOT NULL DEFAULT '',
    -- Set when the speaker moves the take; from then on client events never change its project.
    ADD COLUMN IF NOT EXISTS project_moved_at       TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS deleted_at             TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_voice_assets_personal_pending
    ON voice_assets (user_id, timestamp ASC)
    WHERE deleted_at IS NULL AND personal_memory_status = 'pending';

CREATE INDEX IF NOT EXISTS idx_voice_assets_project_pending
    ON voice_assets (user_id, project_id, timestamp ASC)
    WHERE deleted_at IS NULL AND project_id IS NOT NULL AND project_memory_status = 'pending';

CREATE INDEX IF NOT EXISTS idx_voice_assets_project_ts
    ON voice_assets (project_id, timestamp ASC)
    WHERE deleted_at IS NULL AND project_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_voice_assets_user_sync
    ON voice_assets (user_id, updated_at ASC);

CREATE INDEX IF NOT EXISTS idx_voice_assets_personal_doc
    ON voice_assets (personal_doc_id)
    WHERE personal_doc_id <> '';

CREATE INDEX IF NOT EXISTS idx_voice_assets_project_doc
    ON voice_assets (project_doc_id)
    WHERE project_doc_id <> '';

-- 2. (reserved: the member memory prefs table was removed with the team pool, ADR 0001)

-- 3. Extend usage_ledger for background system jobs (nullable user_id, new job_type values)
ALTER TABLE usage_ledger ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE usage_ledger DROP CONSTRAINT IF EXISTS usage_ledger_job_type_check;
ALTER TABLE usage_ledger ADD CONSTRAINT usage_ledger_job_type_check
    CHECK (job_type IN ('asr', 'polish', 'translate', 'vision', 'organize', 'memory', 'vocab', 'report'));

-- 4. Two-tier personal + team auto-vocabulary tables & per-user tombstone overrides
CREATE TABLE IF NOT EXISTS vocab_terms (
    id          TEXT PRIMARY KEY,
    scope       TEXT NOT NULL CHECK (scope IN ('user', 'team')),
    owner_id    UUID REFERENCES users(id) ON DELETE CASCADE,
    term        TEXT NOT NULL,
    term_key    TEXT NOT NULL,
    sounds_like JSONB NOT NULL DEFAULT '[]'::jsonb,
    source      TEXT NOT NULL CHECK (source IN ('manual', 'learned', 'auto', 'team')),
    state       TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'suggested')),
    hits        INT NOT NULL DEFAULT 0,
    seen        INT NOT NULL DEFAULT 1,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_vocab_terms_user_key
    ON vocab_terms (owner_id, term_key) WHERE scope = 'user';
CREATE UNIQUE INDEX IF NOT EXISTS idx_vocab_terms_team_key
    ON vocab_terms (term_key) WHERE scope = 'team';

CREATE TABLE IF NOT EXISTS user_vocab_overrides (
    user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    term_key          TEXT NOT NULL,
    term              TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('active', 'removed', 'rejected')),
    extra_sounds_like JSONB NOT NULL DEFAULT '[]'::jsonb,
    hits              INT NOT NULL DEFAULT 0,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, term_key)
);

-- 4b. Team vocabulary sources (#17): the public projects each team term was learned from.
-- The nightly round drops a learned team term once none of its source projects is public.
CREATE TABLE IF NOT EXISTS vocab_term_sources (
    term_key   TEXT NOT NULL,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hits       INT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (term_key, project_id)
);
CREATE INDEX IF NOT EXISTS idx_vocab_term_sources_project ON vocab_term_sources (project_id);

-- 5. Project daily reports: one row per (project, date), only for projects with
--    daily_report_enabled. source_watermark is the latest change time among the
--    day's sources when the report was generated; a round skips the project while
--    it is unchanged. summary_text / highlights_json are the main view,
--    sections_json the details (records + member activity), referenced_dates the
--    earlier reports it cites (ascending).
CREATE TABLE IF NOT EXISTS daily_reports (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    report_date      DATE NOT NULL,
    status           TEXT NOT NULL DEFAULT 'updating' CHECK (status IN ('updating', 'finalized')),
    summary_text     TEXT NOT NULL DEFAULT '',
    highlights_json  JSONB NOT NULL DEFAULT '[]'::jsonb,
    content_md       TEXT NOT NULL DEFAULT '',
    sections_json    JSONB NOT NULL DEFAULT '{}'::jsonb,
    source_refs      JSONB NOT NULL DEFAULT '[]'::jsonb,
    referenced_dates JSONB NOT NULL DEFAULT '[]'::jsonb,
    hindsight_doc    TEXT NOT NULL DEFAULT '',
    source_watermark TIMESTAMPTZ,
    generated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, report_date)
);

-- 5b. Which earlier reports a report cites (#12). A report only cites earlier
--     dates, so the graph has no cycles; when a report changes, the reports
--     citing it are found through idx_daily_report_refs_target and regenerated
--     in date order. Rows of a removed report are dropped with it; rows citing
--     a removed date stay until the citing report is regenerated.
CREATE TABLE IF NOT EXISTS daily_report_references (
    project_id             TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    report_date            DATE NOT NULL,
    referenced_report_date DATE NOT NULL,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, report_date, referenced_report_date),
    CHECK (referenced_report_date < report_date)
);
CREATE INDEX IF NOT EXISTS idx_daily_report_refs_target
    ON daily_report_references (project_id, referenced_report_date);

-- 6. Move / delete / change events (#10). Requests only record them; the scheduler
--    consumes them per project in affected_date order and clears the project's bank.
CREATE TABLE IF NOT EXISTS project_report_events (
    id                        TEXT PRIMARY KEY,
    project_id                TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    affected_date             DATE NOT NULL,
    subject_type              TEXT NOT NULL CHECK (subject_type IN ('voice', 'item', 'note')),
    subject_id                TEXT NOT NULL,
    event_type                TEXT NOT NULL CHECK (event_type IN ('move_in', 'move_out', 'change', 'delete')),
    doc_id                    TEXT NOT NULL DEFAULT '',
    requires_overview_rebuild BOOLEAN NOT NULL DEFAULT false,
    status                    TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processed')),
    created_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    processed_at              TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_project_report_events_pending
    ON project_report_events (project_id, affected_date ASC)
    WHERE status = 'pending';

-- 7. Project notes (#13): curated conclusions written by agents via MCP save_memory_note(scope=project).
--    Soft-deleted notes record a delete event so the next scheduler round removes hindsight_doc_id from project_{pid}.
CREATE TABLE IF NOT EXISTS memory_notes (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    author_id        UUID REFERENCES users(id) ON DELETE SET NULL,
    title            TEXT NOT NULL DEFAULT '',
    content          TEXT NOT NULL,
    hindsight_doc_id TEXT NOT NULL UNIQUE,
    deleted_at       TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_memory_notes_project_active
    ON memory_notes (project_id, updated_at DESC)
    WHERE deleted_at IS NULL;

-- 8. Project overview state (#14): tracks refresh watermark, mode, 7-day full rebuild clock,
--    and the full-rebuild flag set when content leaves the project.
CREATE TABLE IF NOT EXISTS mental_model_states (
    project_id           TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    model_id             TEXT NOT NULL DEFAULT 'overview',
    last_refreshed_at    TIMESTAMPTZ,
    last_full_rebuild_at TIMESTAMPTZ,
    last_refresh_mode    TEXT NOT NULL DEFAULT '' CHECK (last_refresh_mode IN ('', 'delta', 'full', 'clear')),
    source_watermark     TIMESTAMPTZ,
    needs_full_rebuild   BOOLEAN NOT NULL DEFAULT false,
    dirty_dates          JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_error           TEXT NOT NULL DEFAULT '',
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
