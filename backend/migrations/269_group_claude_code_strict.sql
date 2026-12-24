ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS claude_code_strict BOOLEAN NOT NULL DEFAULT FALSE;

COMMENT ON COLUMN groups.claude_code_strict IS
    'Whether claude_code_only additionally verifies request headers, session, device, billing marker and system identity';
