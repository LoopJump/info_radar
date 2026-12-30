-- PostgreSQL design fixture. Run in an empty disposable database.
BEGIN;
CREATE TABLE topic (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), name text UNIQUE NOT NULL CHECK (btrim(name)<>''),
 description text NOT NULL DEFAULT '', config jsonb NOT NULL DEFAULT '{}',
 enabled boolean NOT NULL DEFAULT true, revision bigint NOT NULL DEFAULT 1
);
CREATE TABLE source (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), connector text NOT NULL, canonical_url text NOT NULL,
 scope_key text NOT NULL, UNIQUE(connector,canonical_url,scope_key)
);
CREATE TABLE topic_source (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), topic_id uuid NOT NULL REFERENCES topic,
 source_id uuid NOT NULL REFERENCES source, checkpoint jsonb, enabled boolean NOT NULL DEFAULT true,
 revision bigint NOT NULL DEFAULT 1, UNIQUE(topic_id,source_id)
);
CREATE TABLE schedule (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), topic_id uuid REFERENCES topic,
 kind text NOT NULL CHECK(kind IN ('subscription','search','discovery','top10','brief')),
 timezone text NOT NULL, anchor timestamptz NOT NULL, expression text NOT NULL,
 enabled boolean NOT NULL DEFAULT true, next_run_at timestamptz NOT NULL, revision bigint NOT NULL DEFAULT 1,
 CHECK(topic_id IS NOT NULL OR kind IN ('top10','brief'))
);
CREATE UNIQUE INDEX schedule_topic ON schedule(topic_id,kind) WHERE topic_id IS NOT NULL;
CREATE UNIQUE INDEX schedule_global ON schedule(kind) WHERE topic_id IS NULL;
CREATE INDEX schedule_due ON schedule(next_run_at) WHERE enabled;
CREATE TABLE run (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), topic_id uuid REFERENCES topic,
 schedule_id uuid REFERENCES schedule, scheduled_at timestamptz, parent_id uuid REFERENCES run,
 kind text NOT NULL, request_key text UNIQUE, params jsonb NOT NULL DEFAULT '{}',
 status text NOT NULL DEFAULT 'queued' CHECK(status IN ('queued','running','succeeded','failed','partial','cancelled')),
 available_at timestamptz NOT NULL DEFAULT now(), priority smallint NOT NULL DEFAULT 0,
 lease_until timestamptz, fencing_token bigint NOT NULL DEFAULT 0,
 CHECK((schedule_id IS NULL)=(scheduled_at IS NULL)), UNIQUE(schedule_id,scheduled_at)
);
CREATE INDEX runnable ON run(priority DESC,available_at) WHERE status='queued';
CREATE INDEX reclaim ON run(lease_until) WHERE status='running';
CREATE TABLE article (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), canonical_url text NOT NULL UNIQUE,
 title_original text NOT NULL, title_zh text, authors text[] NOT NULL DEFAULT '{}',
 published_at timestamptz, first_seen_at timestamptz NOT NULL DEFAULT now(),
 fingerprint text, summary_zh text, analysis jsonb, analysis_version text
);
CREATE TABLE occurrence (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), article_id uuid NOT NULL REFERENCES article,
 source_id uuid NOT NULL REFERENCES source, external_key text NOT NULL, original_url text NOT NULL,
 run_id uuid NOT NULL REFERENCES run, discovered_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(source_id,external_key)
);
CREATE TABLE topic_article (
 topic_id uuid REFERENCES topic, article_id uuid REFERENCES article, PRIMARY KEY(topic_id,article_id),
 first_ready_at timestamptz, origin text NOT NULL CHECK(origin IN ('subscription','search','backfill')),
 visibility text NOT NULL DEFAULT 'pending' CHECK(visibility IN ('pending','visible','filtered')),
 filter_reason text, scores jsonb, rank_score numeric(6,3) CHECK(rank_score BETWEEN 0 AND 100),
 score_version text, explanation text,
 CHECK(visibility<>'visible' OR (first_ready_at IS NOT NULL AND rank_score IS NOT NULL)),
 CHECK(visibility<>'filtered' OR filter_reason IS NOT NULL)
);
CREATE INDEX feed_order ON topic_article(topic_id,rank_score DESC,article_id) WHERE visibility='visible';
CREATE INDEX feed_time ON topic_article(topic_id,first_ready_at DESC,article_id);
CREATE TABLE reading_state (
 article_id uuid PRIMARY KEY REFERENCES article,
 state text NOT NULL DEFAULT 'unseen' CHECK(state IN ('unseen','seen','read')),
 saved_at timestamptz, seen_at timestamptz, read_at timestamptz, revision bigint NOT NULL DEFAULT 1
);
CREATE TABLE feedback (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), client_event_id uuid NOT NULL UNIQUE,
 article_id uuid NOT NULL REFERENCES article, topic_id uuid REFERENCES topic,
 action text NOT NULL CHECK(action IN ('like','dislike','save','open','deep','revoke')),
 reason text, revokes_id uuid UNIQUE REFERENCES feedback, occurred_at timestamptz NOT NULL DEFAULT now(),
 CHECK((action='revoke')=(revokes_id IS NOT NULL)),CHECK(revokes_id IS DISTINCT FROM id)
);
CREATE INDEX feedback_scope ON feedback(topic_id,article_id,occurred_at DESC);
CREATE TABLE preference_version (
 scope text NOT NULL, kind text NOT NULL CHECK(kind IN ('explicit','learned')),
 version bigint NOT NULL, active boolean NOT NULL, features jsonb NOT NULL,
 evidence_refs uuid[] NOT NULL DEFAULT '{}', PRIMARY KEY(scope,kind,version)
);
CREATE UNIQUE INDEX preference_active ON preference_version(scope,kind) WHERE active;
CREATE TABLE edition (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), scope text NOT NULL,
 kind text NOT NULL CHECK(kind IN ('brief','top10')), window_start timestamptz NOT NULL,
 window_end timestamptz NOT NULL, current_version integer,
 CHECK(window_end>window_start), UNIQUE(scope,kind,window_start,window_end)
);
CREATE TABLE edition_version (
 edition_id uuid REFERENCES edition, version integer CHECK(version>0), coverage jsonb NOT NULL,
 status text NOT NULL, body text, change_note text, input_digest text NOT NULL,
 PRIMARY KEY(edition_id,version), UNIQUE(edition_id,input_digest)
);
ALTER TABLE edition ADD FOREIGN KEY(id,current_version) REFERENCES edition_version(edition_id,version);
CREATE TABLE edition_item (
 edition_id uuid, version integer, article_id uuid REFERENCES article, rank integer CHECK(rank>0),
 title_snapshot text NOT NULL, score_snapshot numeric CHECK(score_snapshot BETWEEN 0 AND 100),
 citation_key text NOT NULL, source_url text NOT NULL, PRIMARY KEY(edition_id,version,article_id),
 UNIQUE(edition_id,version,citation_key), UNIQUE(edition_id,version,rank),
 FOREIGN KEY(edition_id,version) REFERENCES edition_version
);
CREATE TABLE usage_call (
 attempt_id uuid PRIMARY KEY, run_id uuid REFERENCES run, scope text NOT NULL,
 task text NOT NULL, provider text NOT NULL, model text NOT NULL, tokens jsonb,
 price_snapshot jsonb, currency text, cost numeric(18,9) CHECK(cost>=0),
 latency_ms integer CHECK(latency_ms>=0), status text NOT NULL, called_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX usage_time ON usage_call(called_at,scope,task);
COMMIT;
