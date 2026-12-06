-- Legacy devices send a full snapshot on focus. Once a member edits a word
-- online, only explicit edits can change that spelling or its visibility.
ALTER TABLE user_vocab_overrides ADD COLUMN cloud_managed boolean NOT NULL DEFAULT false;
