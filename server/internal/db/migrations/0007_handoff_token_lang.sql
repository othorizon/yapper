-- 0007_handoff_token_lang.sql: Store preferred language on scoped hand-off tokens

ALTER TABLE handoff_tokens
    ADD COLUMN IF NOT EXISTS lang TEXT NOT NULL DEFAULT 'en';
