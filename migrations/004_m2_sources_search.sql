ALTER TABLE source ADD COLUMN config jsonb NOT NULL DEFAULT '{}';
ALTER TABLE article ADD COLUMN fingerprint text;
CREATE INDEX article_fingerprint ON article(fingerprint);

CREATE TABLE source_rule (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  source_id uuid NOT NULL REFERENCES source ON DELETE CASCADE,
  version integer NOT NULL,
  rules jsonb NOT NULL,
  validation jsonb NOT NULL DEFAULT '{}',
  active boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(source_id, version)
);
CREATE UNIQUE INDEX source_rule_active ON source_rule(source_id) WHERE active;

CREATE TABLE source_candidate (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  topic_id uuid NOT NULL REFERENCES topic ON DELETE CASCADE,
  url text NOT NULL,
  canonical_url text NOT NULL,
  title text NOT NULL DEFAULT '',
  reason text NOT NULL DEFAULT '',
  sample_links jsonb NOT NULL DEFAULT '[]',
  provider text NOT NULL DEFAULT '',
  query text NOT NULL DEFAULT '',
  state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','subscribed','dismissed')),
  revision bigint NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(topic_id, canonical_url)
);

CREATE TABLE search_query (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  run_id uuid NOT NULL REFERENCES run ON DELETE CASCADE,
  round integer NOT NULL,
  provider text NOT NULL,
  query text NOT NULL,
  window_start timestamptz,
  window_end timestamptz,
  hit_count integer NOT NULL DEFAULT 0,
  new_count integer NOT NULL DEFAULT 0,
  duration_ms integer,
  status text NOT NULL DEFAULT 'pending',
  error text,
  estimated_cost numeric(18,9),
  currency text,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX search_query_run ON search_query(run_id, round, provider);
CREATE INDEX search_query_dedupe ON search_query(run_id, provider, query, window_start, window_end);

ALTER TABLE schedule DROP CONSTRAINT IF EXISTS schedule_topic_id_key;
ALTER TABLE schedule DROP CONSTRAINT IF EXISTS schedule_kind_check;
ALTER TABLE schedule ADD CONSTRAINT schedule_kind_check CHECK(kind IN ('subscription','search','discovery'));
ALTER TABLE schedule ADD COLUMN scope text NOT NULL DEFAULT '';
UPDATE schedule SET scope='topic/'||topic_id WHERE scope='';
ALTER TABLE schedule ADD CONSTRAINT schedule_scope_kind_key UNIQUE(scope,kind);
