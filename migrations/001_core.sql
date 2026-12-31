CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS schema_migrations (
  version integer PRIMARY KEY,
  applied_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE topic (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name text UNIQUE NOT NULL CHECK (btrim(name) <> ''),
  description text NOT NULL DEFAULT '',
  config jsonb NOT NULL DEFAULT '{}',
  enabled boolean NOT NULL DEFAULT true,
  revision bigint NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE source (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  connector text NOT NULL,
  canonical_url text NOT NULL,
  scope_key text NOT NULL DEFAULT '',
  UNIQUE(connector, canonical_url, scope_key)
);

CREATE TABLE topic_source (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  topic_id uuid NOT NULL REFERENCES topic ON DELETE CASCADE,
  source_id uuid NOT NULL REFERENCES source,
  checkpoint jsonb,
  enabled boolean NOT NULL DEFAULT true,
  revision bigint NOT NULL DEFAULT 1,
  UNIQUE(topic_id, source_id)
);

CREATE TABLE run (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  topic_id uuid REFERENCES topic,
  kind text NOT NULL,
  request_key text UNIQUE,
  params jsonb NOT NULL DEFAULT '{}',
  status text NOT NULL DEFAULT 'queued' CHECK(status IN ('queued','running','succeeded','failed','partial','cancelled')),
  available_at timestamptz NOT NULL DEFAULT now(),
  lease_until timestamptz,
  fencing_token bigint NOT NULL DEFAULT 0,
  error text,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX run_runnable ON run(available_at) WHERE status='queued';

CREATE TABLE article (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  canonical_url text NOT NULL UNIQUE,
  title_original text NOT NULL,
  title_zh text,
  authors text[] NOT NULL DEFAULT '{}',
  published_at timestamptz,
  first_seen_at timestamptz NOT NULL DEFAULT now(),
  summary_zh text,
  analysis jsonb
);

CREATE TABLE occurrence (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  article_id uuid NOT NULL REFERENCES article ON DELETE CASCADE,
  source_id uuid NOT NULL REFERENCES source,
  external_key text NOT NULL,
  original_url text NOT NULL,
  run_id uuid NOT NULL REFERENCES run,
  discovered_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(source_id, external_key)
);

CREATE TABLE topic_article (
  topic_id uuid NOT NULL REFERENCES topic ON DELETE CASCADE,
  article_id uuid NOT NULL REFERENCES article ON DELETE CASCADE,
  first_ready_at timestamptz NOT NULL DEFAULT now(),
  origin text NOT NULL DEFAULT 'subscription',
  rank_score numeric(6,3) NOT NULL DEFAULT 50 CHECK(rank_score BETWEEN 0 AND 100),
  explanation text NOT NULL DEFAULT '',
  PRIMARY KEY(topic_id, article_id)
);
CREATE INDEX feed_order ON topic_article(topic_id, rank_score DESC, article_id);

CREATE TABLE reading_state (
  article_id uuid PRIMARY KEY REFERENCES article ON DELETE CASCADE,
  state text NOT NULL DEFAULT 'unseen' CHECK(state IN ('unseen','seen','read')),
  saved_at timestamptz,
  seen_at timestamptz,
  read_at timestamptz,
  revision bigint NOT NULL DEFAULT 1
);

CREATE TABLE usage_call (
  attempt_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  run_id uuid REFERENCES run,
  task text NOT NULL,
  provider text NOT NULL,
  model text NOT NULL,
  tokens jsonb,
  cost numeric(18,9),
  latency_ms integer,
  status text NOT NULL,
  called_at timestamptz NOT NULL DEFAULT now()
);
