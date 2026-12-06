-- A device can hide a restored word again after it has seen this revision.
ALTER TABLE user_vocab_overrides ADD COLUMN restore_revision bigint NOT NULL DEFAULT 0;
