-- 0009_user_structure_level.sql: Per-user structured dictation quality tier (standard | high).

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS structure_level TEXT NOT NULL DEFAULT 'standard'
        CHECK (structure_level IN ('standard', 'high'));
