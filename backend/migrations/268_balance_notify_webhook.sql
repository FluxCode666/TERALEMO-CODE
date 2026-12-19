ALTER TABLE users ADD COLUMN IF NOT EXISTS balance_notify_webhook_type TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN IF NOT EXISTS balance_notify_webhook_url TEXT NOT NULL DEFAULT '';
