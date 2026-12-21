SET LOCAL search_path = assistant, public;

-- Only the worker receives the connector's authenticated subject. Never store
-- provider credentials in the workspace or in the inference input.
CREATE TABLE connector_accounts (
    id text PRIMARY KEY,
    account text NOT NULL,
    operations text[] NOT NULL,
    seen_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE connector_events (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    connector text NOT NULL REFERENCES connector_accounts,
    account text NOT NULL,
    remote_id text NOT NULL,
    body text NOT NULL,
    topic_id uuid REFERENCES topics,
    received_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    run_info jsonb,
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','delivered','silent','failed')),
    UNIQUE(connector,account,remote_id)
);
CREATE INDEX connector_inbox ON connector_events(received_at) WHERE state IN ('queued','running');
CREATE INDEX connector_activity ON connector_events(started_at DESC);

-- chat_requests owns the immutable payload and the owner's decision.
-- Only the dispatch state is mutable here. Never replay an uncertain write.
CREATE TABLE connector_writes (
    request_id uuid PRIMARY KEY REFERENCES chat_requests,
    connector text NOT NULL REFERENCES connector_accounts,
    account text NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN
        ('pending','declined','approved','executing','completed','failed','unknown','expired')),
    changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX connector_ready ON connector_writes(connector,changed_at) WHERE state='approved';
CREATE INDEX connector_expiry ON connector_writes(changed_at) WHERE state IN ('pending','approved','executing');

CREATE TABLE push_devices (
    id uuid PRIMARY KEY,
    token text NOT NULL UNIQUE,
    quiet boolean NOT NULL,
    zone text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE approval_push (
    request_id uuid REFERENCES connector_writes ON DELETE CASCADE,
    device_id uuid REFERENCES push_devices ON DELETE CASCADE,
    due_at timestamptz NOT NULL DEFAULT now(),
    attempts integer NOT NULL DEFAULT 0,
    PRIMARY KEY(request_id,device_id)
);
CREATE INDEX approval_push_due ON approval_push(due_at);
GRANT SELECT,INSERT,UPDATE ON connector_events,connector_accounts TO assistant_chat;
GRANT SELECT,INSERT,UPDATE(state,changed_at) ON connector_writes TO assistant_chat;
GRANT SELECT,INSERT,UPDATE,DELETE ON push_devices,approval_push TO assistant_chat;
