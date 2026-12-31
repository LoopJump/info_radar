CREATE TABLE admin_account (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 password_hash text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE auth_session (
 token_hash text PRIMARY KEY,
 csrf_token text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 last_seen_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL
);
CREATE INDEX auth_session_expiry ON auth_session(expires_at);
ALTER TABLE topic_article ALTER COLUMN rank_score DROP NOT NULL;
ALTER TABLE topic_article ALTER COLUMN rank_score DROP DEFAULT;
ALTER TABLE topic_article ALTER COLUMN first_ready_at DROP NOT NULL;
ALTER TABLE topic_article ALTER COLUMN first_ready_at DROP DEFAULT;
ALTER TABLE topic_article ADD COLUMN visibility text NOT NULL DEFAULT 'pending'
 CHECK(visibility IN ('pending','visible','filtered'));
ALTER TABLE topic_article ADD COLUMN filter_reason text;
-- The preceding implementation did not perform analysis. Existing defaults are not evidence.
UPDATE topic_article SET rank_score=NULL, first_ready_at=NULL;
ALTER TABLE topic_article ADD CHECK(visibility<>'visible' OR (rank_score IS NOT NULL AND first_ready_at IS NOT NULL));
ALTER TABLE topic_article ADD CHECK(visibility<>'filtered' OR filter_reason IS NOT NULL);
ALTER TABLE usage_call ADD COLUMN scope text NOT NULL DEFAULT 'shared';
ALTER TABLE usage_call ADD COLUMN price_snapshot jsonb;
ALTER TABLE usage_call ADD COLUMN currency text;
CREATE INDEX usage_time ON usage_call(called_at,scope,task);
