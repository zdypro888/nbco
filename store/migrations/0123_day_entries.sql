-- A private source for work that has no native NBCO object. No URLs,
-- executable actions, cross-user assignments or copies of existing tasks.
CREATE TABLE day_entries (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 source text NOT NULL CHECK (char_length(source) BETWEEN 1 AND 32),
 external_key text CHECK (char_length(external_key) BETWEEN 1 AND 160),
 request_key text,
 title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 120),
 note text NOT NULL DEFAULT '' CHECK (char_length(note)<=2000),
 deadline timestamptz,
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 closed_at timestamptz,
 UNIQUE(user_id,source,external_key),
 UNIQUE(user_id,request_key)
);
CREATE INDEX day_entries_open ON day_entries(user_id,source,deadline) WHERE closed_at IS NULL;
