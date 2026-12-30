-- A review captures just the submitted definition and an explicit synthetic
-- example. The personal script (including its test history) stays private.
CREATE TABLE script_shares (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    script_id BIGINT NOT NULL REFERENCES script_tools(id),
    author_id BIGINT NOT NULL REFERENCES users(id),
    source_version BIGINT NOT NULL CHECK(source_version>0),
    snapshot JSONB NOT NULL,
    example JSONB NOT NULL,
    revision BIGINT NOT NULL DEFAULT 1,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK(status IN ('pending','tested','rejected','withdrawn','published','superseded','stopped')),
    tested_runtime TEXT NOT NULL DEFAULT '',
    tested_by BIGINT REFERENCES users(id),
    reviewed_by BIGINT REFERENCES users(id),
    members BIGINT[] NOT NULL DEFAULT '{}',
    note TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX script_share_open ON script_shares(script_id) WHERE status IN ('pending','tested');
CREATE UNIQUE INDEX script_share_live ON script_shares(script_id) WHERE status IN ('published','stopped');
CREATE INDEX script_share_author ON script_shares(author_id,id DESC);

ALTER TABLE script_tools
    ADD COLUMN share_id BIGINT UNIQUE REFERENCES script_shares(id),
    ADD COLUMN shared_with BIGINT[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT reviewed_script_scope CHECK (
        (share_id IS NULL AND cardinality(shared_with)=0) OR
        (share_id IS NOT NULL AND cardinality(shared_with)>0 AND NOT personal AND candidate_id IS NULL
            AND required_action='use_toolbox' AND runtime IN ('python','javascript','shell'))
    );
