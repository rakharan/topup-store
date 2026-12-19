ALTER TABLE csrf_tokens ADD COLUMN IF NOT EXISTS session_id VARCHAR(64);
CREATE INDEX IF NOT EXISTS idx_csrf_tokens_session ON csrf_tokens(session_id) WHERE session_id IS NOT NULL;
