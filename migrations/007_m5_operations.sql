ALTER TABLE auth_session ADD COLUMN developer_until timestamptz;
ALTER TABLE run ADD COLUMN trigger text NOT NULL DEFAULT 'manual';
ALTER TABLE run_step ADD COLUMN duration_ms integer;
ALTER TABLE run_step ADD COLUMN diagnostics jsonb NOT NULL DEFAULT '{}';

CREATE TABLE change_log (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  target text NOT NULL,
  actor text NOT NULL DEFAULT 'admin',
  before_version text,
  after_version text,
  diff jsonb NOT NULL DEFAULT '{}',
  validation jsonb NOT NULL DEFAULT '{}',
  rollback_of uuid REFERENCES change_log(id),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX change_log_created ON change_log(created_at DESC);

CREATE TABLE config_state (
  singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
  version integer NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO config_state(singleton,version) VALUES(true,0) ON CONFLICT(singleton) DO NOTHING;

CREATE TABLE config_import_preview (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  config jsonb NOT NULL,
  preview jsonb NOT NULL,
  config_version integer NOT NULL,
  expires_at timestamptz NOT NULL DEFAULT now()+interval '30 minutes',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX config_import_preview_expiry ON config_import_preview(expires_at);

CREATE TABLE provider (
  id text PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{1,40}$'),
  kind text NOT NULL CHECK(kind IN ('model','search')),
  label text NOT NULL DEFAULT '',
  model text NOT NULL DEFAULT '',
  credential_ref text NOT NULL DEFAULT '',
  endpoint_ref text NOT NULL DEFAULT '',
  price_ref text NOT NULL DEFAULT '',
  enabled boolean NOT NULL DEFAULT true,
  revision bigint NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO provider(id,kind,label,model,credential_ref,endpoint_ref,price_ref,enabled)
VALUES ('deepseek','model','DeepSeek','deepseek-flash','DEEPSEEK_API_KEY_FILE','','MODEL_PRICE_FILE',true)
ON CONFLICT(id) DO NOTHING;

CREATE TABLE model_route (
  task text PRIMARY KEY,
  primary_provider text REFERENCES provider(id) ON DELETE SET NULL,
  fallback_provider text REFERENCES provider(id) ON DELETE SET NULL,
  revision bigint NOT NULL DEFAULT 1,
  updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO model_route(task,primary_provider,fallback_provider) VALUES
 ('standard_analysis','deepseek',NULL),
 ('relevance','deepseek',NULL),
 ('event_compare','deepseek',NULL),
 ('deep_analysis','deepseek',NULL),
 ('brief','deepseek',NULL),
 ('topic_draft','deepseek',NULL),
 ('search_plan','deepseek',NULL)
ON CONFLICT(task) DO NOTHING;

CREATE TABLE event_log (
  id bigserial PRIMARY KEY,
  type text NOT NULL,
  payload jsonb NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX event_log_created ON event_log(created_at);
