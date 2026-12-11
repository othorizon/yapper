-- 0008_item_project_shared.sql: Items in projects are private by default until explicitly shared within the project.

ALTER TABLE items ADD COLUMN IF NOT EXISTS project_shared BOOLEAN NOT NULL DEFAULT false;

CREATE INDEX IF NOT EXISTS idx_items_project_shared
    ON items (project_id, updated_at DESC)
    WHERE deleted_at IS NULL AND project_shared = true;
