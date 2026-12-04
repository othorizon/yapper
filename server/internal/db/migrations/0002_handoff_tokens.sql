-- 0002_handoff_tokens.sql: Scoped temporary tokens for MCP-free remote agent hand-off API

CREATE TABLE IF NOT EXISTS handoff_tokens (
    id           TEXT PRIMARY KEY,
    handoff_id   TEXT NOT NULL,
    user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_prefix TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    item_ids     TEXT[] NOT NULL,
    allow_write  BOOLEAN NOT NULL DEFAULT FALSE,
    last_used_at TIMESTAMPTZ,
    expires_at   TIMESTAMPTZ NOT NULL,
    revoked_at   TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_handoff_tokens_user ON handoff_tokens (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_handoff_tokens_handoff ON handoff_tokens (handoff_id);
