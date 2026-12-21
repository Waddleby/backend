-- Bootstrap once in an empty, dedicated PostgreSQL 19 database.
-- Run as the migration owner with CREATEROLE and extension privileges.
-- Service logins are provisioned separately. No passwords in migrations.
BEGIN;
CREATE ROLE assistant_app NOLOGIN;
CREATE ROLE assistant_worker NOLOGIN;
CREATE ROLE assistant_broker NOLOGIN;
CREATE ROLE assistant_queue NOLOGIN;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
CREATE EXTENSION IF NOT EXISTS btree_gist WITH SCHEMA public;
CREATE SCHEMA assistant;
CREATE SCHEMA pgboss;
GRANT USAGE,CREATE ON SCHEMA pgboss TO assistant_queue;
REVOKE ALL ON SCHEMA assistant, pgboss FROM PUBLIC;
SET LOCAL search_path = assistant, public;
ALTER DEFAULT PRIVILEGES IN SCHEMA assistant REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
CREATE DOMAIN revision AS bigint CHECK (VALUE > 0);
CREATE DOMAIN sha256 AS bytea CHECK (octet_length(VALUE) = 32);

-- Account and authority. "owner" is the sole paired person in this database.
CREATE TABLE devices (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  platform text NOT NULL CHECK (platform IN ('iphone','mac')),
  label text NOT NULL, public_key bytea NOT NULL UNIQUE,
  paired_at timestamptz NOT NULL DEFAULT now(), revoked_at timestamptz,
  last_sync bigint NOT NULL DEFAULT 0 CHECK (last_sync >= 0), sync_epoch uuid
);
CREATE TABLE presence (
  device_id uuid REFERENCES devices ON DELETE CASCADE, window_id uuid,
  foreground boolean NOT NULL, focused_type text, focused_id uuid,
  composing boolean NOT NULL, last_input_at timestamptz,
  heartbeat_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(device_id,window_id)
);
CREATE INDEX presence_fresh ON presence(heartbeat_at DESC) WHERE foreground;
CREATE TABLE commands (
  device_id uuid REFERENCES devices, command_id uuid, body_hash sha256 NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(), result jsonb NOT NULL,
  PRIMARY KEY(device_id,command_id)
);
CREATE TABLE policies (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  name text UNIQUE NOT NULL, rules jsonb NOT NULL, paused boolean NOT NULL DEFAULT false,
  updated_by uuid REFERENCES devices, updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE sources (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  provider text NOT NULL CHECK (provider IN ('gmail','calendar','slack','fake')),
  account_key text NOT NULL, label text NOT NULL, disconnected_at timestamptz,
  UNIQUE(provider,account_key)
);
CREATE TABLE grants (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  source_id uuid NOT NULL REFERENCES sources, purpose text NOT NULL CHECK
    (purpose IN ('preview','on_demand','background','import','learn','execute')),
  scope_key text NOT NULL, scope jsonb NOT NULL, exclusions jsonb NOT NULL DEFAULT '[]',
  model_allowed boolean NOT NULL DEFAULT false, audience text[] NOT NULL DEFAULT '{owner}',
  approved_by uuid NOT NULL REFERENCES devices, starts_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz, revoked_at timestamptz,
  UNIQUE(id,source_id), CHECK (expires_at IS NULL OR expires_at > starts_at)
);
CREATE UNIQUE INDEX active_grant ON grants(source_id,scope_key,purpose) WHERE revoked_at IS NULL;
CREATE TABLE credentials (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), source_id uuid REFERENCES sources,
  device_id uuid REFERENCES devices, kind text NOT NULL, ciphertext bytea NOT NULL,
  key_version integer NOT NULL, updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK (num_nonnulls(source_id,device_id) <= 1),
  UNIQUE NULLS NOT DISTINCT(source_id,device_id,kind)
);
CREATE TABLE source_cursors (
  source_id uuid REFERENCES sources, scope_key text, rev revision NOT NULL DEFAULT 1,
  cursor_value text, page_token text, published_generation bigint NOT NULL DEFAULT 0,
  staging_generation bigint, covered_through timestamptz, last_poll_at timestamptz,
  health text NOT NULL CHECK (health IN ('initial','current','gap','rebuilding','stopped')),
  PRIMARY KEY(source_id,scope_key)
);
CREATE TABLE coverage_gaps (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), source_id uuid NOT NULL, scope_key text NOT NULL,
  started_at timestamptz NOT NULL, ended_at timestamptz, reason text NOT NULL,
  repaired boolean NOT NULL DEFAULT false,
  FOREIGN KEY(source_id,scope_key) REFERENCES source_cursors,
  CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE TABLE events (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), source_id uuid NOT NULL REFERENCES sources,
  object_key text NOT NULL, provider_rev text NOT NULL, kind text NOT NULL,
  occurred_at timestamptz NOT NULL, arrived_at timestamptz NOT NULL DEFAULT now(),
  grant_id uuid NOT NULL, grant_rev revision NOT NULL,
  origin text NOT NULL CHECK (origin IN ('live','baseline','import','repair','echo','fixture')),
  actor_key text, cause_id uuid, depth smallint NOT NULL DEFAULT 0 CHECK (depth BETWEEN 0 AND 4),
  relevant_hash sha256 NOT NULL, body jsonb, expires_at timestamptz NOT NULL,
  quarantined_reason text, erased_at timestamptz, routed_at timestamptz,
  FOREIGN KEY(grant_id,source_id) REFERENCES grants(id,source_id),
  UNIQUE(source_id,object_key,provider_rev), UNIQUE(source_id,id),
  CHECK (erased_at IS NULL OR body IS NULL)
);
CREATE INDEX event_inbox ON events(arrived_at,id) WHERE routed_at IS NULL AND erased_at IS NULL;
CREATE INDEX event_expiry ON events(expires_at) WHERE body IS NOT NULL;
CREATE TABLE event_envelopes (
  source_id uuid, envelope_key text, event_id uuid NOT NULL, received_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(source_id,envelope_key), FOREIGN KEY(source_id,event_id) REFERENCES events(source_id,id)
);
-- A stable event can be a member of multiple sync generations.
CREATE TABLE source_projection (
  source_id uuid, scope_key text, generation bigint, object_key text, event_id uuid NOT NULL,
  PRIMARY KEY(source_id,scope_key,generation,object_key),
  FOREIGN KEY(source_id,scope_key) REFERENCES source_cursors,
  FOREIGN KEY(source_id,event_id) REFERENCES events(source_id,id)
);

CREATE TABLE topics (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  slug text NOT NULL UNIQUE, name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 100),
  is_chat boolean NOT NULL DEFAULT false, pinned boolean NOT NULL DEFAULT false,
  state text NOT NULL DEFAULT 'active' CHECK (state IN ('active','done','archived')),
  icon text NOT NULL DEFAULT 'bubble.left' CHECK (icon ~ '^[a-z0-9.]{1,64}$'),
  created_by text NOT NULL DEFAULT 'user' CHECK (created_by IN ('user','agent')),
  creation_reason text NOT NULL CHECK (length(btrim(creation_reason)) BETWEEN 1 AND 240),
  origin_attempt_id uuid, created_at timestamptz NOT NULL DEFAULT now(),
  status_line text NOT NULL DEFAULT '' CHECK (length(status_line)<=100 AND status_line !~ '[[:cntrl:]]'),
  unread_count integer NOT NULL DEFAULT 0 CHECK (unread_count >= 0),
  needs_attention boolean NOT NULL DEFAULT false, last_activity_at timestamptz NOT NULL DEFAULT now(),
  done_at timestamptz, auto_done_after timestamptz, merged_into uuid REFERENCES topics,
  subject_key text,
  purpose text NOT NULL DEFAULT '' CHECK (length(purpose) <= 500),
  notes text NOT NULL DEFAULT '' CHECK (length(notes) <= 8000),
  private boolean NOT NULL DEFAULT false, muted_until timestamptz, archived_at timestamptz,
  CHECK (NOT is_chat OR (name='Chat' AND state='active' AND NOT private AND created_by='user')),
  CHECK (created_by <> 'agent' OR (origin_attempt_id IS NOT NULL AND subject_key IS NOT NULL)),
  CHECK ((state='archived') = (archived_at IS NOT NULL)),
  CHECK (state <> 'done' OR done_at IS NOT NULL),
  CHECK (state <> 'active' OR done_at IS NULL),
  CHECK (merged_into IS NULL OR (merged_into <> id AND state='archived'))
);
-- Keep the root stable across renames, erasure and merges.
CREATE FUNCTION protect_chat() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
  IF TG_OP='DELETE' THEN
    IF OLD.is_chat THEN RAISE EXCEPTION 'cannot remove Chat' USING ERRCODE='23514'; END IF;
    RETURN OLD;
  END IF;
  IF OLD.is_chat IS DISTINCT FROM NEW.is_chat
     OR (OLD.is_chat AND (OLD.slug,OLD.id) IS DISTINCT FROM (NEW.slug,NEW.id)) THEN
    RAISE EXCEPTION 'cannot change Chat identity' USING ERRCODE='23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER chat_identity BEFORE UPDATE OR DELETE ON topics
  FOR EACH ROW EXECUTE FUNCTION protect_chat();
CREATE UNIQUE INDEX single_chat ON topics(is_chat) WHERE is_chat;
CREATE UNIQUE INDEX topic_subject ON topics(subject_key) WHERE state <> 'archived' AND subject_key IS NOT NULL;
CREATE INDEX topic_menu ON topics(state,pinned DESC,last_activity_at DESC,id) WHERE NOT is_chat;
CREATE INDEX topic_close ON topics(auto_done_after) WHERE state='active' AND NOT is_chat;
INSERT INTO topics(slug,name,is_chat,creation_reason) VALUES ('main','Chat',true,'Owner setup');
-- A selection narrows existing grants. Grant revision drift disables the link.
CREATE TABLE topic_sources (
  topic_id uuid REFERENCES topics, grant_id uuid REFERENCES grants,
  grant_rev revision NOT NULL, PRIMARY KEY(topic_id,grant_id)
);
CREATE INDEX topic_sources_grant ON topic_sources(grant_id);

-- Clients can address a file revision only. Physical deduplication is internal.
CREATE TABLE blobs (
  bytes bytea NOT NULL CHECK (octet_length(bytes) BETWEEN 1 AND 10485760),
  digest sha256 GENERATED ALWAYS AS (pg_catalog.sha256(bytes)) STORED PRIMARY KEY,
  size_bytes integer GENERATED ALWAYS AS (octet_length(bytes)) STORED,
  UNIQUE(digest,size_bytes)
);
CREATE TABLE files (
  id uuid, rev revision, purpose text NOT NULL CHECK (purpose IN ('avatar','attachment')),
  name text, media_type text NOT NULL, size_bytes integer NOT NULL CHECK (size_bytes BETWEEN 1 AND 10485760),
  digest sha256, uploaded_by uuid NOT NULL REFERENCES devices,
  created_at timestamptz NOT NULL DEFAULT now(), erased_at timestamptz,
  PRIMARY KEY(id,rev), UNIQUE(id,rev,purpose),
  FOREIGN KEY(digest,size_bytes) REFERENCES blobs(digest,size_bytes),
  CHECK ((digest IS NULL) = (erased_at IS NOT NULL)),
  CHECK (erased_at IS NULL OR name IS NULL),
  CHECK (purpose <> 'avatar' OR (media_type='image/png' AND size_bytes <= 2097152))
);
CREATE INDEX files_blob ON files(digest) WHERE digest IS NOT NULL;
CREATE TABLE personas (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), singleton boolean UNIQUE NOT NULL DEFAULT true CHECK (singleton)
);
-- Append only. Latest rev for the one persona is current. Undo appends another revision.
CREATE TABLE persona_revisions (
  id uuid REFERENCES personas, rev revision, name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 48),
  tone text NOT NULL CHECK (tone IN ('neutral','warm','direct')),
  verbosity text NOT NULL CHECK (verbosity IN ('brief','balanced','detailed')),
  proactivity text NOT NULL CHECK (proactivity IN ('quiet','balanced','proactive')),
  language text NOT NULL CHECK (length(language) BETWEEN 2 AND 35),
  avatar_kind text NOT NULL CHECK (avatar_kind IN ('builtin','image')),
  character_key text CHECK (character_key IN ('owl','fox')),
  palette text CHECK (palette IN ('blue','amber','sage')), motion smallint CHECK (motion BETWEEN 0 AND 100),
  image_id uuid, image_rev revision,
  image_purpose text GENERATED ALWAYS AS ('avatar'::text) STORED,
  changed_by uuid REFERENCES devices, changed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(id,rev), FOREIGN KEY(image_id,image_rev,image_purpose) REFERENCES files(id,rev,purpose),
  CHECK (rev=1 OR changed_by IS NOT NULL),
  CHECK ((avatar_kind='builtin' AND num_nonnulls(character_key,palette,motion)=3
           AND num_nonnulls(image_id,image_rev)=0) OR
         (avatar_kind='image' AND num_nonnulls(character_key,palette,motion)=0
           AND num_nonnulls(image_id,image_rev)=2))
);
WITH seed AS (INSERT INTO personas DEFAULT VALUES RETURNING id)
INSERT INTO persona_revisions(id,rev,name,tone,verbosity,proactivity,language,avatar_kind,character_key,palette,motion)
  SELECT id,1,'Assistant','neutral','balanced','balanced','en','builtin','owl','blue',50 FROM seed;
CREATE TABLE commitments (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  topic_id uuid NOT NULL REFERENCES topics, kind text NOT NULL CHECK
    (kind IN ('brief','routine','watch','follow_up','task','reminder','chat','maintenance')),
  origin text NOT NULL CHECK (origin IN ('default','user','inferred')),
  owner text NOT NULL CHECK (owner IN ('user','assistant')),
  state text NOT NULL CHECK (state IN ('observing','watching','working','waiting_user',
    'waiting_external','waiting_time','done','cancelled','failed')),
  objective text NOT NULL, stop_condition text NOT NULL, waiting_for text,
  expected_by timestamptz, next_check_at timestamptz, latest_useful_at timestamptz,
  deadline timestamptz, checkpoint jsonb NOT NULL DEFAULT '{}', coverage jsonb NOT NULL DEFAULT '{}',
  evidence jsonb NOT NULL DEFAULT '[]', risk_ceiling smallint NOT NULL DEFAULT 0 CHECK (risk_ceiling BETWEEN 0 AND 3),
  reporting text NOT NULL CHECK (reporting IN ('every','changes','action','activity')),
  needs_recheck boolean NOT NULL DEFAULT false, closed_at timestamptz,
  updated_at timestamptz NOT NULL DEFAULT now(),
  task_group text GENERATED ALWAYS AS (CASE
    WHEN kind IN ('chat','maintenance') THEN NULL
    WHEN state='working' THEN 'working'
    WHEN state='waiting_user' THEN 'waiting_on_you'
    WHEN state IN ('watching','waiting_time','waiting_external') THEN 'scheduled'
    WHEN state='done' THEN 'recently_done' END) STORED,
  CHECK ((state IN ('done','cancelled','failed')) = (closed_at IS NOT NULL)),
  CHECK (closed_at IS NULL OR next_check_at IS NULL),
  CHECK (deadline IS NULL OR latest_useful_at IS NULL OR latest_useful_at <= deadline)
);
-- One internal responsibility for deterministic topic checks, never a model profile.
CREATE UNIQUE INDEX one_housekeeper ON commitments(kind) WHERE kind='maintenance';
INSERT INTO commitments(topic_id,kind,origin,owner,state,objective,stop_condition,reporting)
  SELECT id,'maintenance','default','assistant','watching','Update topic status and close quiet topics',
         'Installation retired','activity' FROM topics WHERE is_chat;
CREATE INDEX commitment_wake ON commitments(next_check_at) WHERE closed_at IS NULL;
CREATE INDEX tasks_global ON commitments(task_group,updated_at DESC,id DESC) WHERE task_group IS NOT NULL;
CREATE INDEX tasks_in_topic ON commitments(topic_id,task_group,updated_at DESC,id DESC) WHERE task_group IS NOT NULL;
CREATE INDEX commitments_history ON commitments(closed_at DESC,id DESC) WHERE closed_at IS NOT NULL;
CREATE TABLE routines (
  id uuid, rev revision, commitment_id uuid NOT NULL REFERENCES commitments,
  source_id uuid REFERENCES sources, grant_id uuid, trigger_kind text NOT NULL CHECK
    (trigger_kind IN ('daily','interval','event','once')),
  trigger_spec jsonb NOT NULL, tz text NOT NULL, precheck jsonb NOT NULL,
  procedure_key text NOT NULL, procedure_rev revision NOT NULL,
  destination uuid NOT NULL REFERENCES topics, expires_at timestamptz,
  hourly_cap integer NOT NULL CHECK (hourly_cap BETWEEN 1 AND 200),
  mode text NOT NULL CHECK (mode IN ('observing','enabled','paused','retired')),
  baseline_hash sha256, created_at timestamptz NOT NULL DEFAULT now(), superseded_at timestamptz,
  PRIMARY KEY(id,rev), FOREIGN KEY(grant_id,source_id) REFERENCES grants(id,source_id),
  CHECK ((grant_id IS NULL) = (source_id IS NULL))
);
CREATE UNIQUE INDEX routine_head ON routines(id) WHERE superseded_at IS NULL;
CREATE INDEX routine_source ON routines(source_id) WHERE superseded_at IS NULL;
CREATE TABLE occurrences (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), commitment_id uuid NOT NULL REFERENCES commitments,
  commitment_rev revision NOT NULL, routine_id uuid, routine_rev revision,
  trigger_key text NOT NULL, cause text NOT NULL, initiator text NOT NULL, event_id uuid REFERENCES events,
  local_slot timestamp, tz text, intended_at timestamptz NOT NULL, due_at timestamptz NOT NULL,
  state text NOT NULL CHECK (state IN ('scheduled','ready','leased','parked','done','cancelled','failed')),
  generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
  disposition text, reason text, created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(commitment_id,trigger_key), FOREIGN KEY(routine_id,routine_rev) REFERENCES routines MATCH FULL,
  CHECK ((local_slot IS NULL) = (tz IS NULL))
);
CREATE INDEX occurrence_due ON occurrences(due_at,id) WHERE state IN ('scheduled','ready');
CREATE UNIQUE INDEX one_lease ON occurrences(commitment_id) WHERE state='leased';
CREATE TABLE wake_outbox (
  occurrence_id uuid REFERENCES occurrences ON DELETE CASCADE, generation bigint,
  due_at timestamptz NOT NULL, enqueued_at timestamptz, PRIMARY KEY(occurrence_id,generation)
);
CREATE INDEX wake_send ON wake_outbox(due_at) WHERE enqueued_at IS NULL;
CREATE TABLE response_claims (
  causal_key text PRIMARY KEY, occurrence_id uuid NOT NULL REFERENCES occurrences,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE attempts (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  occurrence_id uuid NOT NULL REFERENCES occurrences, generation bigint NOT NULL CHECK (generation > 0),
  profile text NOT NULL CHECK (profile IN ('triage','observe','chat','draft','maintenance')),
  state text NOT NULL CHECK (state IN ('leased','running','succeeded','parked','failed','lost','cancelled')),
  lease_owner uuid, lease_until timestamptz, started_at timestamptz NOT NULL DEFAULT now(),
  ends_by timestamptz NOT NULL, ended_at timestamptz, limits jsonb NOT NULL,
  thread_id text, turn_id text, model text, assessment jsonb, outcome text,
  UNIQUE(occurrence_id,generation),
  CHECK (profile <> 'maintenance' OR num_nonnulls(thread_id,turn_id,model,assessment)=0),
  CHECK ((state IN ('leased','running')) = (ended_at IS NULL)),
  CHECK ((lease_owner IS NULL) = (lease_until IS NULL)),
  CHECK ((lease_owner IS NOT NULL) = (ended_at IS NULL)),
  CHECK (ends_by > started_at AND (lease_until IS NULL OR lease_until <= ends_by))
);
CREATE UNIQUE INDEX attempt_active ON attempts(occurrence_id) WHERE ended_at IS NULL;
CREATE INDEX attempt_reap ON attempts(lease_until) WHERE ended_at IS NULL;
CREATE INDEX attempt_history ON attempts(started_at DESC,id DESC);
ALTER TABLE topics ADD FOREIGN KEY(origin_attempt_id) REFERENCES attempts DEFERRABLE INITIALLY DEFERRED;
CREATE TABLE budgets (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  local_day date NOT NULL, zone text NOT NULL, pool text NOT NULL CHECK (pool IN ('all','background')),
  limit_micros bigint NOT NULL CHECK (limit_micros >= 0),
  reserved_micros bigint NOT NULL DEFAULT 0 CHECK (reserved_micros >= 0),
  spent_micros bigint NOT NULL DEFAULT 0 CHECK (spent_micros >= 0),
  UNIQUE(local_day,zone,pool)
);
CREATE TABLE plan_limits (
  account_key text, limit_id text, observed_at timestamptz NOT NULL,
  ordinary_allowed boolean, spend_blocked boolean, reached_type text,
  primary_window jsonb, secondary_window jsonb, needs_refresh boolean NOT NULL DEFAULT false,
  PRIMARY KEY(account_key,limit_id)
);
-- Two constant-cost overview reads. Only broker refreshes these sanitized projections.
CREATE TABLE settings_summaries (
  kind text PRIMARY KEY CHECK (kind IN ('usage_summary','connection_health')),
  id uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  as_of timestamptz NOT NULL, stale_after timestamptz NOT NULL CHECK (stale_after > as_of),
  data jsonb NOT NULL CHECK (jsonb_typeof(data)='object' AND octet_length(data::text) <= 32768)
);
CREATE TABLE token_pools (
  local_day date, zone text, pool text CHECK (pool IN ('all','background')),
  token_limit bigint NOT NULL CHECK (token_limit >= 0),
  reserved bigint NOT NULL DEFAULT 0 CHECK (reserved >= 0),
  used bigint NOT NULL DEFAULT 0 CHECK (used >= 0),
  PRIMARY KEY(local_day,zone,pool)
);
CREATE TABLE usage_entries (
  attempt_id uuid PRIMARY KEY REFERENCES attempts, budget_id uuid NOT NULL REFERENCES budgets,
  background_id uuid REFERENCES budgets, price_rev text NOT NULL, reserved_tokens bigint NOT NULL CHECK (reserved_tokens >= 0),
  reserved_micros bigint NOT NULL CHECK (reserved_micros >= 0),
  actual_micros bigint CHECK (actual_micros >= 0), usage jsonb, settled_at timestamptz
);

-- Intersecting effective ranges may coexist only in disjoint knowledge intervals.
CREATE TABLE facts (
  id uuid, rev revision, scope_key text NOT NULL, claim_key text NOT NULL,
  topic_id uuid REFERENCES topics, value jsonb, valid_during tstzrange NOT NULL,
  recorded_during tstzrange NOT NULL, trust text NOT NULL CHECK (trust IN ('owner','source','inferred')),
  confidence numeric(4,3) NOT NULL CHECK (confidence BETWEEN 0 AND 1),
  audience text[] NOT NULL, state text NOT NULL CHECK (state IN ('accepted','proposed','disputed','erased')),
  expires_at timestamptz, PRIMARY KEY(id,rev),
  CHECK (NOT isempty(valid_during) AND NOT isempty(recorded_during)),
  CHECK (state <> 'erased' OR value IS NULL),
  EXCLUDE USING gist (scope_key WITH =, claim_key WITH =, valid_during WITH &&, recorded_during WITH &&)
    WHERE (state='accepted')
);
CREATE INDEX fact_current ON facts(scope_key,claim_key) WHERE upper_inf(recorded_during);
CREATE TABLE context_manifests (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), attempt_id uuid NOT NULL UNIQUE REFERENCES attempts,
  purpose text NOT NULL, audience text[] NOT NULL, policy_id uuid NOT NULL REFERENCES policies,
  policy_rev revision NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
  token_estimate integer NOT NULL CHECK (token_estimate >= 0), truncated boolean NOT NULL DEFAULT false,
  persona_id uuid NOT NULL, persona_rev revision NOT NULL, instruction_template text NOT NULL,
  instruction_hash sha256 NOT NULL, FOREIGN KEY(persona_id,persona_rev) REFERENCES persona_revisions,
  sealed_at timestamptz, invalidated_at timestamptz
);
-- Typed, versioned references. The broker checks polymorphic targets under lock.
-- Input -> manifest -> output, plus direct evidence -> fact or draft -> intent.
CREATE TABLE dependencies (
  input_type text, input_id uuid, input_rev revision,
  output_type text, output_id uuid, output_rev revision,
  reason text NOT NULL, PRIMARY KEY(input_type,input_id,input_rev,output_type,output_id,output_rev),
  CHECK ((input_type,input_id,input_rev) <> (output_type,output_id,output_rev))
);
CREATE INDEX dependencies_back ON dependencies(output_type,output_id,output_rev);
CREATE TABLE tool_calls (
  attempt_id uuid REFERENCES attempts, call_id text, name text NOT NULL, args_hash sha256 NOT NULL,
  reply jsonb, created_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(attempt_id,call_id)
);
CREATE TABLE drafts (
  id uuid, rev revision, commitment_id uuid NOT NULL REFERENCES commitments,
  manifest_id uuid REFERENCES context_manifests, content jsonb, content_hash sha256 NOT NULL,
  invalidated_at timestamptz, created_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(id,rev)
);
CREATE TABLE operations (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  commitment_id uuid NOT NULL REFERENCES commitments, action_key text NOT NULL,
  source_id uuid NOT NULL, grant_id uuid NOT NULL, grant_rev revision NOT NULL,
  policy_id uuid NOT NULL REFERENCES policies, policy_rev revision NOT NULL,
  draft_id uuid NOT NULL, draft_rev revision NOT NULL, manifest_id uuid NOT NULL REFERENCES context_manifests,
  intent jsonb, intent_hash sha256 NOT NULL, dependencies_hash sha256 NOT NULL,
  state text NOT NULL CHECK (state IN ('pending','authorized','dispatching','sent','failed','unknown','cancelled')),
  created_at timestamptz NOT NULL DEFAULT now(), dispatch_at timestamptz,
  receipt jsonb, reason text, reconciled_at timestamptz,
  FOREIGN KEY(draft_id,draft_rev) REFERENCES drafts, FOREIGN KEY(grant_id,source_id) REFERENCES grants(id,source_id),
  UNIQUE(commitment_id,action_key,intent_hash), CHECK (state <> 'sent' OR receipt IS NOT NULL),
  CHECK (state NOT IN ('dispatching','unknown','sent') OR dispatch_at IS NOT NULL),
  CHECK (intent IS NOT NULL OR state IN ('cancelled','sent','failed','unknown'))
);
CREATE UNIQUE INDEX action_fence ON operations(commitment_id,action_key)
  WHERE state IN ('pending','authorized','dispatching','unknown','sent');
CREATE INDEX reconcile ON operations(dispatch_at) WHERE state IN ('dispatching','unknown');
CREATE TABLE approvals (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  operation_id uuid NOT NULL REFERENCES operations, intent_hash sha256 NOT NULL,
  draft_rev revision NOT NULL, policy_rev revision NOT NULL, grant_rev revision NOT NULL,
  dependencies_hash sha256 NOT NULL, expires_at timestamptz NOT NULL,
  state text NOT NULL CHECK (state IN ('pending','approved','declined','expired','invalidated','consumed')),
  created_at timestamptz NOT NULL DEFAULT now(), decided_at timestamptz, decided_by uuid REFERENCES devices,
  CHECK (expires_at > created_at),
  CHECK (state NOT IN ('approved','declined','consumed') OR (decided_by IS NOT NULL AND decided_at IS NOT NULL))
);
CREATE UNIQUE INDEX approval_active ON approvals(operation_id) WHERE state IN ('pending','approved');
CREATE INDEX approval_expiry ON approvals(expires_at) WHERE state IN ('pending','approved');

-- Object revision changes on every edit. material_rev changes only on a new decision.
CREATE TABLE items (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  commitment_id uuid NOT NULL REFERENCES commitments, topic_id uuid NOT NULL REFERENCES topics,
  decision_key text NOT NULL UNIQUE, material_rev revision NOT NULL DEFAULT 1, material_hash sha256 NOT NULL,
  manifest_id uuid REFERENCES context_manifests, approval_id uuid REFERENCES approvals,
  outcome text NOT NULL CHECK (outcome IN ('update','brief','decision','interrupt')),
  kind text NOT NULL, summary text, components jsonb, evidence jsonb NOT NULL DEFAULT '[]',
  reason text NOT NULL, needs_input boolean NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
  earliest_at timestamptz NOT NULL, latest_useful_at timestamptz, snoozed_until timestamptz,
  acknowledged_at timestamptz, resolved_at timestamptz, invalidated_at timestamptz,
  CHECK (material_rev <= rev)
);
CREATE INDEX open_items ON items(topic_id,latest_useful_at) WHERE resolved_at IS NULL AND invalidated_at IS NULL;
CREATE INDEX pending_input ON items(latest_useful_at,id) WHERE needs_input AND resolved_at IS NULL AND invalidated_at IS NULL;
CREATE TABLE item_receipts (
  item_id uuid REFERENCES items, material_rev revision, device_id uuid REFERENCES devices,
  delivered_at timestamptz NOT NULL, seen_at timestamptz, PRIMARY KEY(item_id,material_rev,device_id),
  CHECK (seen_at IS NULL OR seen_at >= delivered_at)
);
CREATE TABLE deliveries (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), item_id uuid NOT NULL REFERENCES items,
  material_rev revision NOT NULL, round_no integer NOT NULL DEFAULT 0 CHECK (round_no >= 0),
  device_id uuid REFERENCES devices, due_at timestamptz NOT NULL, bound_at timestamptz NOT NULL,
  alarm boolean NOT NULL DEFAULT false, quota_day date, reason text NOT NULL,
  state text NOT NULL CHECK (state IN ('deferred','reserved','submitted','unknown','cancelled','suppressed')),
  submitted_at timestamptz, UNIQUE(item_id,material_rev,round_no),
  CHECK (state NOT IN ('reserved','submitted','unknown') OR (device_id IS NOT NULL AND quota_day IS NOT NULL))
);
CREATE INDEX delivery_due ON deliveries(due_at) WHERE state='deferred';
CREATE INDEX push_quota ON deliveries(quota_day) WHERE NOT alarm AND state IN ('reserved','submitted','unknown');
CREATE TABLE decisions (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), occurrence_id uuid NOT NULL REFERENCES occurrences,
  attempt_id uuid REFERENCES attempts, item_id uuid REFERENCES items, material_rev revision,
  outcome text NOT NULL CHECK (outcome IN ('silent','record','update','brief','decision','interrupt')),
  reason_code text NOT NULL, evidence jsonb NOT NULL DEFAULT '[]', coverage jsonb NOT NULL,
  policy_rev revision NOT NULL, at_time timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX decisions_by_run ON decisions(occurrence_id,at_time);
CREATE TABLE messages (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  topic_id uuid NOT NULL REFERENCES topics, reply_to uuid REFERENCES messages,
  author text NOT NULL CHECK (author IN ('owner','assistant','system')),
  body text, manifest_id uuid REFERENCES context_manifests,
  modality text NOT NULL DEFAULT 'text' CHECK (modality IN ('text','voice')),
  call_id uuid, utterance_id uuid UNIQUE, transcript_state text,
  quiet boolean NOT NULL DEFAULT false, change_id uuid UNIQUE,
  CHECK ((modality='text' AND num_nonnulls(call_id,utterance_id,transcript_state)=0) OR
         (modality='voice' AND author='owner' AND call_id IS NOT NULL AND utterance_id IS NOT NULL
          AND transcript_state IS NOT DISTINCT FROM 'final')),
  CHECK (change_id IS NULL OR (quiet AND author='system')),
  created_at timestamptz NOT NULL DEFAULT now(), erased_at timestamptz,
  CHECK (erased_at IS NULL OR body IS NULL)
);
CREATE INDEX message_history ON messages(topic_id,created_at DESC,id);
CREATE TABLE attachments (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), file_id uuid NOT NULL, file_rev revision NOT NULL,
  purpose text GENERATED ALWAYS AS ('attachment'::text) STORED,
  message_id uuid REFERENCES messages ON DELETE CASCADE, draft_id uuid, draft_rev revision,
  position smallint NOT NULL CHECK (position BETWEEN 0 AND 9),
  CHECK (num_nonnulls(message_id,draft_id)=1),
  FOREIGN KEY(draft_id,draft_rev) REFERENCES drafts MATCH FULL ON DELETE CASCADE,
  FOREIGN KEY(file_id,file_rev,purpose) REFERENCES files(id,rev,purpose),
  UNIQUE(message_id,position), UNIQUE(draft_id,draft_rev,position)
);
CREATE INDEX attachment_file ON attachments(file_id,file_rev);
CREATE TABLE message_refs (
  message_id uuid REFERENCES messages ON DELETE CASCADE, position integer CHECK (position >= 0),
  target_type text NOT NULL, target_id uuid NOT NULL, posted_rev revision NOT NULL,
  PRIMARY KEY(message_id,position)
);
CREATE INDEX refs_target ON message_refs(target_type,target_id);
CREATE TABLE changes (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), target_type text NOT NULL, target_id uuid NOT NULL,
  old_rev bigint NOT NULL, new_rev revision NOT NULL, actor text NOT NULL CHECK (actor IN ('agent','owner','system')), reason text NOT NULL,
  diff jsonb, inverse jsonb, reverts uuid REFERENCES changes, created_at timestamptz NOT NULL DEFAULT now(),
  device_id uuid REFERENCES devices, command_id uuid, origin_attempt_id uuid REFERENCES attempts,
  undo_blocked_reason text, group_id uuid NOT NULL DEFAULT gen_random_uuid(),
  CHECK (old_rev >= 0 AND new_rev > old_rev),
  CHECK (actor <> 'owner' OR (device_id IS NOT NULL AND command_id IS NOT NULL)),
  CHECK (actor <> 'agent' OR origin_attempt_id IS NOT NULL),
  UNIQUE(target_type,target_id,new_rev)
);
ALTER TABLE messages ADD FOREIGN KEY(change_id) REFERENCES changes;
-- Delay until commit so the audit row and the system message can reference one another.
CREATE FUNCTION require_topic_notice() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
  IF NEW.inverse IS NULL OR NOT EXISTS (
    SELECT FROM assistant.messages m JOIN assistant.topics t ON t.id=m.topic_id
    WHERE m.change_id=NEW.id AND m.quiet AND m.author='system' AND t.is_chat
  ) THEN
    RAISE EXCEPTION 'agent topic change needs inverse and quiet Chat line' USING ERRCODE='23514';
  END IF;
  RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER topic_notice AFTER INSERT ON changes DEFERRABLE INITIALLY DEFERRED
  FOR EACH ROW WHEN (NEW.actor='agent' AND NEW.target_type='topic')
  EXECUTE FUNCTION require_topic_notice();
CREATE INDEX changes_group ON changes(group_id);
CREATE INDEX changes_timeline ON changes(created_at DESC,id DESC);
CREATE UNIQUE INDEX one_undo ON changes(reverts) WHERE reverts IS NOT NULL;
CREATE TABLE activity_notes (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(), rev revision NOT NULL DEFAULT 1,
  decision_id uuid NOT NULL REFERENCES decisions, device_id uuid NOT NULL REFERENCES devices,
  note text NOT NULL CHECK (length(note) <= 1000), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notes_for_decision ON activity_notes(decision_id);
CREATE INDEX decisions_timeline ON decisions(at_time DESC,id DESC);
CREATE TABLE forget_journal (
  id uuid PRIMARY KEY, ordinal bigint NOT NULL UNIQUE, target_mac sha256 NOT NULL,
  requested_at timestamptz NOT NULL, blocked_at timestamptz NOT NULL, external_checkpoint text NOT NULL,
  purged_at timestamptz, remaining jsonb NOT NULL DEFAULT '[]'
);
CREATE TABLE sync_clock (
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  epoch uuid NOT NULL DEFAULT gen_random_uuid(), head bigint NOT NULL DEFAULT 0,
  floor bigint NOT NULL DEFAULT 0, CHECK (floor BETWEEN 0 AND head)
);
INSERT INTO sync_clock DEFAULT VALUES;
CREATE TABLE sync_batches (
  seq bigint PRIMARY KEY CHECK (seq > 0), created_at timestamptz NOT NULL DEFAULT now(),
  refs jsonb NOT NULL CHECK (jsonb_typeof(refs) = 'array' AND jsonb_array_length(refs) > 0)
);
CREATE INDEX sync_retention ON sync_batches(created_at);

-- Only sanitized projection fields for the app. Broker returns exact owner-only
-- review content and authorized evidence on demand. No worker SQL endpoint.
REVOKE ALL ON ALL TABLES IN SCHEMA assistant FROM PUBLIC;
GRANT USAGE ON SCHEMA assistant TO assistant_app, assistant_worker, assistant_broker;
GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA assistant TO assistant_broker;
REVOKE UPDATE ON persona_revisions FROM assistant_broker;
GRANT SELECT ON settings_summaries TO assistant_app;
GRANT SELECT ON topics,messages,message_refs,items,item_receipts,commitments,
  routines,devices,presence,sync_clock,sync_batches,commands,decisions,budgets TO assistant_app;
GRANT SELECT(id,rev,provider,label,disconnected_at) ON sources TO assistant_app;
GRANT SELECT(source_id,scope_key,covered_through,health,last_poll_at) ON source_cursors TO assistant_app;
GRANT SELECT(id,rev,occurrence_id,profile,state,started_at,ended_at,outcome) ON attempts TO assistant_app;
GRANT SELECT(id,rev,commitment_id,state,created_at,dispatch_at,reason) ON operations TO assistant_app;
GRANT SELECT(id,rev,operation_id,state,expires_at,decided_at) ON approvals TO assistant_app;
GRANT INSERT,UPDATE,DELETE ON presence TO assistant_app;
GRANT UPDATE(last_sync,sync_epoch) ON devices TO assistant_app;
-- Work RPC uses a dedicated login with only this role. Broker performs claims,
-- publication, authorization, receipts and accounting in its own locked transactions.
GRANT SELECT ON occurrences,attempts,commitments,routines,budgets,presence TO assistant_worker;
GRANT SELECT(id,rev,name,paused) ON policies TO assistant_worker;
GRANT SELECT(id,rev,source_id,purpose,expires_at,revoked_at) ON grants TO assistant_worker;
GRANT UPDATE(lease_until) ON attempts TO assistant_worker;
-- No role inheritance between services, no writes to policy, grants, credentials
-- or approval data by the worker. Queue library manages only schema pgboss.
CREATE TABLE schema_versions (
  version integer PRIMARY KEY, checksum text, applied_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO schema_versions(version) VALUES (1);
GRANT SELECT ON schema_versions TO assistant_broker,assistant_app,assistant_worker;
COMMIT;
