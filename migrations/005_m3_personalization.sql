ALTER TABLE article ADD COLUMN merged_into uuid REFERENCES article(id) ON DELETE SET NULL;
CREATE INDEX article_merged_into ON article(merged_into) WHERE merged_into IS NOT NULL;

CREATE TABLE event (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  title text NOT NULL,
  summary text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE event_article (
  event_id uuid NOT NULL REFERENCES event ON DELETE CASCADE,
  article_id uuid NOT NULL REFERENCES article ON DELETE CASCADE,
  role text NOT NULL CHECK(role IN ('primary','duplicate','related','independent')),
  delta_note text NOT NULL DEFAULT '',
  novelty numeric(6,3) CHECK(novelty IS NULL OR novelty BETWEEN 0 AND 100),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(event_id, article_id)
);
CREATE UNIQUE INDEX event_article_article_unique ON event_article(article_id);
CREATE INDEX event_article_event ON event_article(event_id, created_at);

CREATE TABLE feedback (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  article_id uuid NOT NULL REFERENCES article ON DELETE CASCADE,
  scope text NOT NULL CHECK(scope = 'global' OR scope LIKE 'topic/%'),
  action text NOT NULL CHECK(action IN ('like','dislike','revoke')),
  reason text NOT NULL DEFAULT '',
  revokes_id uuid REFERENCES feedback(id),
  occurred_at timestamptz NOT NULL DEFAULT now(),
  client_event_id text NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK((action = 'revoke') = (revokes_id IS NOT NULL))
);
CREATE INDEX feedback_article_scope ON feedback(article_id, scope, occurred_at DESC);
CREATE INDEX feedback_revokes ON feedback(revokes_id) WHERE revokes_id IS NOT NULL;

CREATE TABLE preference_version (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  scope text NOT NULL,
  kind text NOT NULL CHECK(kind IN ('explicit','learned')),
  version integer NOT NULL CHECK(version > 0),
  values jsonb NOT NULL DEFAULT '{}',
  evidence_refs jsonb NOT NULL DEFAULT '[]',
  input_cutoff timestamptz NOT NULL DEFAULT now(),
  config_version text NOT NULL DEFAULT 'm3.v1',
  active boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(scope, kind, version)
);
CREATE UNIQUE INDEX preference_active ON preference_version(scope, kind) WHERE active;
CREATE INDEX preference_scope ON preference_version(scope, kind, version DESC);

CREATE TABLE preference_reset (
  scope text NOT NULL,
  kind text NOT NULL CHECK(kind IN ('explicit','learned')),
  reset_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(scope, kind)
);

CREATE TABLE deep_analysis (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  article_id uuid NOT NULL REFERENCES article ON DELETE CASCADE,
  input_fingerprint text NOT NULL,
  model text NOT NULL,
  template_version text NOT NULL DEFAULT 'deep.v1',
  scope text NOT NULL DEFAULT 'global',
  status text NOT NULL CHECK(status IN ('succeeded','failed','unavailable')),
  result jsonb,
  error text,
  limitation text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX deep_analysis_cache ON deep_analysis(article_id, input_fingerprint, model, template_version) WHERE status = 'succeeded';
CREATE INDEX deep_analysis_article ON deep_analysis(article_id, created_at DESC);

ALTER TABLE topic_article ADD COLUMN score_detail jsonb NOT NULL DEFAULT '{}';
ALTER TABLE topic_article ADD COLUMN exploration boolean NOT NULL DEFAULT false;
CREATE INDEX topic_article_visible_order ON topic_article(topic_id, visibility, rank_score DESC, article_id);
CREATE INDEX topic_article_ready_order ON topic_article(topic_id, visibility, first_ready_at DESC, article_id);

CREATE INDEX reading_event_article ON reading_event(article_id, action, occurred_at);
