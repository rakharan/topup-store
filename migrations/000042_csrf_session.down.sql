DROP INDEX IF EXISTS idx_csrf_tokens_session;
ALTER TABLE csrf_tokens DROP COLUMN IF EXISTS session_id;
