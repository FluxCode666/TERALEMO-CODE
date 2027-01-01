ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS antigravity_cli_only BOOLEAN NOT NULL DEFAULT FALSE;

COMMENT ON COLUMN groups.antigravity_cli_only IS
    'Whether a gemini group only accepts requests from the Antigravity CLI (agy)';
