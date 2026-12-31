ALTER TABLE schedule DROP CONSTRAINT IF EXISTS schedule_kind_check;
ALTER TABLE schedule ALTER COLUMN topic_id DROP NOT NULL;
ALTER TABLE schedule ADD CONSTRAINT schedule_kind_check CHECK(kind IN ('subscription','search','discovery','top10','brief'));

CREATE TABLE edition (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  scope text NOT NULL CHECK(scope='global' OR scope LIKE 'topic/%'),
  kind text NOT NULL CHECK(kind IN ('top10','brief')),
  window_start timestamptz NOT NULL,
  window_end timestamptz NOT NULL,
  timezone text NOT NULL DEFAULT 'Asia/Shanghai',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK(window_end > window_start),
  UNIQUE(scope, kind, window_start, window_end)
);
CREATE INDEX edition_scope_kind ON edition(scope, kind, window_end DESC);

CREATE TABLE edition_version (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  edition_id uuid NOT NULL REFERENCES edition ON DELETE CASCADE,
  version integer NOT NULL CHECK(version > 0),
  status text NOT NULL CHECK(status IN ('published','partial')),
  coverage jsonb NOT NULL DEFAULT '{}',
  body jsonb NOT NULL DEFAULT '{}',
  change_note text NOT NULL DEFAULT '',
  input_digest text NOT NULL,
  current boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(edition_id, version)
);
CREATE UNIQUE INDEX edition_version_current ON edition_version(edition_id) WHERE current;
CREATE INDEX edition_version_edition ON edition_version(edition_id, version DESC);

CREATE TABLE edition_item (
  version_id uuid NOT NULL REFERENCES edition_version ON DELETE CASCADE,
  rank integer NOT NULL CHECK(rank > 0),
  article_id uuid NOT NULL REFERENCES article ON DELETE CASCADE,
  citation_key text NOT NULL DEFAULT '',
  title_snapshot text NOT NULL,
  source_url text NOT NULL DEFAULT '',
  score_snapshot numeric(6,3),
  topic_id uuid REFERENCES topic ON DELETE SET NULL,
  event_id uuid REFERENCES event ON DELETE SET NULL,
  PRIMARY KEY(version_id, rank),
  UNIQUE(version_id, article_id),
  UNIQUE(version_id, citation_key)
);
CREATE INDEX edition_item_article ON edition_item(article_id);
CREATE INDEX occurrence_run ON occurrence(run_id);

INSERT INTO schedule(topic_id,scope,kind,interval_minutes,timezone,enabled,next_run_at)
VALUES
 (NULL,'global','top10',1440,'Asia/Shanghai',true,(date_trunc('day', now() AT TIME ZONE 'Asia/Shanghai') + interval '1 day') AT TIME ZONE 'Asia/Shanghai'),
 (NULL,'global','brief',1440,'Asia/Shanghai',true,(date_trunc('day', now() AT TIME ZONE 'Asia/Shanghai') + interval '1 day') AT TIME ZONE 'Asia/Shanghai')
ON CONFLICT(scope,kind) DO NOTHING;

INSERT INTO schedule(topic_id,scope,kind,interval_minutes,timezone,enabled,next_run_at)
SELECT t.id, 'topic/'||t.id, k.kind, 1440, 'Asia/Shanghai', true, (date_trunc('day', now() AT TIME ZONE 'Asia/Shanghai') + interval '1 day') AT TIME ZONE 'Asia/Shanghai'
FROM topic t CROSS JOIN (VALUES ('top10'),('brief')) AS k(kind)
ON CONFLICT(scope,kind) DO NOTHING;
