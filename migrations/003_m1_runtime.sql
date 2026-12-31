CREATE TABLE schedule (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), topic_id uuid NOT NULL UNIQUE REFERENCES topic,
 kind text NOT NULL DEFAULT 'subscription' CHECK(kind='subscription'),
 interval_minutes integer NOT NULL DEFAULT 120 CHECK(interval_minutes BETWEEN 1 AND 10080),
 timezone text NOT NULL DEFAULT 'Asia/Shanghai', enabled boolean NOT NULL DEFAULT true,
 next_run_at timestamptz NOT NULL DEFAULT now(), revision bigint NOT NULL DEFAULT 1
);
ALTER TABLE run ADD COLUMN schedule_id uuid REFERENCES schedule;
ALTER TABLE run ADD COLUMN scheduled_at timestamptz;
ALTER TABLE run ADD COLUMN parent_id uuid REFERENCES run;
ALTER TABLE run ADD COLUMN attempt integer NOT NULL DEFAULT 0;
ALTER TABLE run ADD COLUMN result jsonb;
ALTER TABLE run ADD COLUMN finished_at timestamptz;
CREATE UNIQUE INDEX run_schedule_once ON run(schedule_id,scheduled_at);
CREATE INDEX run_lease ON run(lease_until) WHERE status='running';
CREATE TABLE run_step (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), run_id uuid NOT NULL REFERENCES run,
 source_id uuid REFERENCES source, status text NOT NULL, count integer NOT NULL DEFAULT 0,
 error_code text, created_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE topic_source ADD COLUMN last_success_at timestamptz;
ALTER TABLE topic_source ADD COLUMN last_error text;
ALTER TABLE topic_source ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE topic_source ADD COLUMN initial_days integer NOT NULL DEFAULT 7 CHECK(initial_days BETWEEN 0 AND 365);
ALTER TABLE topic_source ADD COLUMN baseline_keys jsonb NOT NULL DEFAULT '[]';
ALTER TABLE topic_source ADD COLUMN initialized boolean NOT NULL DEFAULT false;
ALTER TABLE article ADD COLUMN analysis_version text;
ALTER TABLE topic_article ADD COLUMN scores jsonb;
ALTER TABLE topic_article ADD COLUMN score_version text;
CREATE TABLE source_preview (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), url text NOT NULL, metadata jsonb NOT NULL,
 expires_at timestamptz NOT NULL DEFAULT now()+interval '15 minutes'
);
CREATE TABLE idempotency (
 key text PRIMARY KEY, route text NOT NULL, request_hash text NOT NULL,
 response jsonb NOT NULL, status integer NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE reading_event (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), article_id uuid NOT NULL REFERENCES article,
 action text NOT NULL, occurred_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE login_limit (
 key text PRIMARY KEY, attempts integer NOT NULL, window_start timestamptz NOT NULL
);
CREATE TABLE feed_snapshot (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), query_hash text NOT NULL,
 items jsonb NOT NULL, as_of timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL DEFAULT now()+interval '1 hour'
);
CREATE INDEX feed_snapshot_expiry ON feed_snapshot(expires_at);
ALTER TABLE usage_call ADD COLUMN template_version text NOT NULL DEFAULT 'm1.v1';
