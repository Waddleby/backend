SET LOCAL search_path=assistant,public;

-- Coding threads from T3 Code, as the gateway last read them. They keep the
-- cards in a conversation current. A thread leaves with its project or with
-- the account.
CREATE TABLE coding_threads(
 connector text NOT NULL,
 thread text NOT NULL,
 card jsonb NOT NULL CHECK(jsonb_typeof(card)='object' AND octet_length(card::text)<=8192),
 changed_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(connector,thread)
);
CREATE INDEX coding_threads_recent ON coding_threads(changed_at DESC);

-- What an agent waits for. A row without a request is too new to mention or is
-- held until the owner's work hours. T3 Code decides when it is over.
CREATE TABLE coding_inputs(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 connector text NOT NULL,
 remote_id text NOT NULL,
 thread text NOT NULL,
 questions jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(questions)='array' AND octet_length(questions::text)<=65536),
 seen_at timestamptz NOT NULL DEFAULT now(),
 request_id uuid UNIQUE REFERENCES chat_requests ON DELETE CASCADE,
 closed_at timestamptz,
 outcome text NOT NULL DEFAULT '' CHECK(outcome IN ('','resolved','expired','cancelled'))
);
CREATE UNIQUE INDEX coding_inputs_open ON coding_inputs(connector,remote_id) WHERE closed_at IS NULL;

-- The last notice about a sign-in that ends, so each one is sent once.
CREATE TABLE coding_accounts(
 connector text PRIMARY KEY,
 notice text NOT NULL DEFAULT ''
);
GRANT SELECT,INSERT,UPDATE,DELETE ON coding_threads,coding_inputs,coding_accounts TO assistant_chat;
