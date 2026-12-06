-- 0001_init.sql: Blurt Cloud Team Edition schema

CREATE TABLE IF NOT EXISTS schema_migrations (
    version     TEXT PRIMARY KEY,
    applied_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 1. Users & Auth
CREATE TABLE IF NOT EXISTS users (
    id                 UUID PRIMARY KEY,
    oidc_issuer        TEXT NOT NULL,
    oidc_sub           TEXT NOT NULL,
    email              TEXT NOT NULL DEFAULT '',
    display_name       TEXT NOT NULL DEFAULT '',
    avatar_url         TEXT NOT NULL DEFAULT '',
    role               TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
    status             TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    token_limit        BIGINT NOT NULL DEFAULT 50000000,
    token_used         BIGINT NOT NULL DEFAULT 0,
    asr_seconds_limit  BIGINT NOT NULL DEFAULT 360000,
    asr_seconds_used   BIGINT NOT NULL DEFAULT 0,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (oidc_issuer, oidc_sub)
);

CREATE INDEX IF NOT EXISTS idx_users_email ON users (lower(email));

CREATE TABLE IF NOT EXISTS refresh_tokens (
    id          UUID PRIMARY KEY,
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash  TEXT NOT NULL UNIQUE,
    device_name TEXT NOT NULL DEFAULT '',
    expires_at  TIMESTAMPTZ NOT NULL,
    revoked_at  TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_refresh_tokens_user ON refresh_tokens (user_id);

CREATE TABLE IF NOT EXISTS mcp_tokens (
    id           TEXT PRIMARY KEY,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    token_prefix TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    last_used_at TIMESTAMPTZ,
    expires_at   TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_mcp_tokens_user ON mcp_tokens (user_id);

-- 2. Provider Config & Usage Ledger
CREATE TABLE IF NOT EXISTS provider_configs (
    provider          TEXT PRIMARY KEY,
    base_url          TEXT NOT NULL,
    api_key_encrypted TEXT NOT NULL DEFAULT '',
    models_json       JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_by        UUID REFERENCES users(id),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS usage_ledger (
    id                TEXT PRIMARY KEY,
    user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    model             TEXT NOT NULL,
    job_type          TEXT NOT NULL CHECK (job_type IN ('asr', 'polish', 'translate', 'vision', 'organize')),
    prompt_tokens     BIGINT NOT NULL DEFAULT 0,
    completion_tokens BIGINT NOT NULL DEFAULT 0,
    total_tokens      BIGINT NOT NULL DEFAULT 0,
    asr_seconds       BIGINT NOT NULL DEFAULT 0,
    take_id           TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_usage_ledger_user_ts ON usage_ledger (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_usage_ledger_created ON usage_ledger (created_at DESC);

-- 3. OSS Cloud Drive Files
CREATE TABLE IF NOT EXISTS user_files (
    id            TEXT PRIMARY KEY,
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    category      TEXT NOT NULL CHECK (category IN ('voice_memo', 'screenshot', 'recording', 'item_media', 'asr_audio')),
    object_key    TEXT NOT NULL UNIQUE,
    filename      TEXT NOT NULL DEFAULT '',
    sha256        TEXT NOT NULL DEFAULT '',
    size_bytes    BIGINT NOT NULL DEFAULT 0,
    content_type  TEXT NOT NULL DEFAULT 'application/octet-stream',
    etag          TEXT NOT NULL DEFAULT '',
    upload_id     TEXT NOT NULL DEFAULT '',
    local_meta    JSONB NOT NULL DEFAULT '{}'::jsonb,
    status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'committed')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    committed_at  TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_user_files_user_cat ON user_files (user_id, category, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_user_files_user_sha ON user_files (user_id, sha256) WHERE status = 'committed' AND sha256 <> '';

-- 4. Cloud Projects & Items + 2-Level ACL
CREATE TABLE IF NOT EXISTS projects (
    id          TEXT PRIMARY KEY,
    owner_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key         TEXT NOT NULL,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    -- Chosen by the owner. project_shares only take effect while invite_only.
    visibility  TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('public', 'invite_only', 'private')),
    -- Owner-only switches: daily report and standing overview for this project (any visibility).
    daily_report_enabled BOOLEAN NOT NULL DEFAULT false,
    overview_enabled     BOOLEAN NOT NULL DEFAULT false,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at  TIMESTAMPTZ,
    -- Set once a deleted project's memory bank is gone from Hindsight; until then
    -- every scheduler round retries (docs/design/hindsight-memory.md §3.3).
    memory_purged_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_projects_owner ON projects (owner_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_projects_public ON projects (id) WHERE deleted_at IS NULL AND visibility = 'public';

CREATE TABLE IF NOT EXISTS project_shares (
    project_id     TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    target_user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    permission     TEXT NOT NULL CHECK (permission IN ('read', 'write')),
    shared_by      UUID NOT NULL REFERENCES users(id),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, target_user_id)
);

CREATE INDEX IF NOT EXISTS idx_project_shares_target ON project_shares (target_user_id);

CREATE TABLE IF NOT EXISTS items (
    id          TEXT PRIMARY KEY,
    project_id  TEXT REFERENCES projects(id) ON DELETE SET NULL,
    owner_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    item_code   TEXT NOT NULL DEFAULT '',
    visibility  TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'shared')),
    kind        TEXT NOT NULL DEFAULT 'note',
    state       TEXT NOT NULL DEFAULT 'new' CHECK (state IN ('new', 'todo', 'handed_off', 'in_progress', 'to_verify', 'done', 'wontfix', 'discarded')),
    title       TEXT NOT NULL,
    body_md     TEXT NOT NULL DEFAULT '',
    quote       TEXT NOT NULL DEFAULT '',
    severity    TEXT NOT NULL DEFAULT '',
    attachments JSONB NOT NULL DEFAULT '[]'::jsonb,
    work_meta   JSONB NOT NULL DEFAULT '{}'::jsonb,
    source_meta JSONB NOT NULL DEFAULT '{}'::jsonb,
    version     INT NOT NULL DEFAULT 1,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at  TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_items_owner ON items (owner_id, updated_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_items_project ON items (project_id, updated_at DESC) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS item_shares (
    item_id        TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    target_user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    permission     TEXT NOT NULL CHECK (permission IN ('read', 'write')),
    shared_by      UUID NOT NULL REFERENCES users(id),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (item_id, target_user_id)
);

CREATE INDEX IF NOT EXISTS idx_item_shares_target ON item_shares (target_user_id);

-- 5. Cloud Organize Jobs
CREATE TABLE IF NOT EXISTS organize_jobs (
    id              TEXT PRIMARY KEY,
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    project_id      TEXT REFERENCES projects(id) ON DELETE SET NULL,
    job_type        TEXT NOT NULL CHECK (job_type IN ('cards', 'recording')),
    input_refs      JSONB NOT NULL DEFAULT '{}'::jsonb,
    status          TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
    result_item_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    summary         TEXT NOT NULL DEFAULT '',
    error_message   TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at     TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_organize_jobs_user ON organize_jobs (user_id, created_at DESC);

-- 6. Enterprise Voice Assets (Hindsight-Ready)
CREATE TABLE IF NOT EXISTS voice_assets (
    id             TEXT PRIMARY KEY,
    take_id        TEXT NOT NULL UNIQUE,
    user_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    timestamp      TIMESTAMPTZ NOT NULL DEFAULT now(),
    source_type    TEXT NOT NULL DEFAULT 'dictation' CHECK (source_type IN ('dictation', 'voice_memo', 'recording')),
    audio_path     TEXT NOT NULL DEFAULT '',
    audio_file_id  TEXT REFERENCES user_files(id) ON DELETE SET NULL,
    raw_text       TEXT NOT NULL DEFAULT '',
    polished_text  TEXT NOT NULL DEFAULT '',
    corrected_text TEXT,
    duration_ms    INT NOT NULL DEFAULT 0,
    asr_model      TEXT NOT NULL DEFAULT '',
    polish_model   TEXT NOT NULL DEFAULT '',
    metadata       JSONB NOT NULL DEFAULT '{}'::jsonb,
    memory_status  TEXT NOT NULL DEFAULT 'pending' CHECK (memory_status IN ('pending', 'processing', 'indexed', 'failed')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_voice_assets_user_ts ON voice_assets (user_id, timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_voice_assets_memory ON voice_assets (memory_status, created_at ASC);
