-- 0003_hindsight_memory.sql: Hindsight enterprise memory, privacy prefs, two-tier auto-vocab, daily reports, and background job metering.

-- 1. User memory & dictation privacy preferences (App blacklist defaults to empty)
CREATE TABLE IF NOT EXISTS user_memory_prefs (
    user_id                 UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    share_dictation_to_team BOOLEAN NOT NULL DEFAULT true,
    excluded_apps           JSONB NOT NULL DEFAULT '[]'::jsonb,
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 2. Extend voice_assets: split personal/team memory state, app identity, team summary & soft-delete tombstones
ALTER TABLE voice_assets
    ADD COLUMN IF NOT EXISTS app_name               TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS app_bundle             TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS personal_memory_status TEXT NOT NULL DEFAULT 'pending'
        CHECK (personal_memory_status IN ('pending', 'processing', 'indexed', 'skipped', 'deleted', 'failed')),
    ADD COLUMN IF NOT EXISTS personal_doc_id        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS team_memory_status     TEXT NOT NULL DEFAULT 'pending'
        CHECK (team_memory_status IN ('pending', 'processing', 'included', 'excluded', 'filtered_non_work', 'failed')),
    ADD COLUMN IF NOT EXISTS team_exclude_reason    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS team_summary           TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS team_doc_id            TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS deleted_at             TIMESTAMPTZ;

-- Pre-feature safety boundary: existing voice_assets before this migration only go to personal memory, never leaked to team memory.
UPDATE voice_assets
SET team_memory_status = 'excluded',
    team_exclude_reason = 'pre_feature'
WHERE team_memory_status = 'pending'
  AND team_exclude_reason = '';

CREATE INDEX IF NOT EXISTS idx_voice_assets_personal_pending
    ON voice_assets (user_id, timestamp ASC)
    WHERE deleted_at IS NULL AND personal_memory_status = 'pending';

CREATE INDEX IF NOT EXISTS idx_voice_assets_team_pending
    ON voice_assets (user_id, timestamp ASC)
    WHERE deleted_at IS NULL AND team_memory_status = 'pending';

CREATE INDEX IF NOT EXISTS idx_voice_assets_user_sync
    ON voice_assets (user_id, updated_at ASC);

CREATE INDEX IF NOT EXISTS idx_voice_assets_personal_doc
    ON voice_assets (personal_doc_id)
    WHERE personal_doc_id <> '';

CREATE INDEX IF NOT EXISTS idx_voice_assets_team_doc
    ON voice_assets (team_doc_id)
    WHERE team_doc_id <> '';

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

-- 5. Pre-aggregated team / project / user daily reports
CREATE TABLE IF NOT EXISTS daily_reports (
    id            TEXT PRIMARY KEY,
    report_date   DATE NOT NULL,
    scope         TEXT NOT NULL CHECK (scope IN ('team', 'project', 'user')),
    project_id    TEXT REFERENCES projects(id) ON DELETE CASCADE,
    user_id       UUID REFERENCES users(id) ON DELETE CASCADE,
    status        TEXT NOT NULL DEFAULT 'updating' CHECK (status IN ('updating', 'finalized')),
    content_md    TEXT NOT NULL DEFAULT '',
    sections_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    source_refs   JSONB NOT NULL DEFAULT '[]'::jsonb,
    hindsight_doc TEXT NOT NULL DEFAULT '',
    generated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_daily_reports_unique
    ON daily_reports (report_date, scope, COALESCE(project_id, ''), COALESCE(user_id, '00000000-0000-0000-0000-000000000000'::uuid));
