-- Registration, tests, and approval refer to a specific revision. Existing
-- Starlark tools keep their test status. Other runtimes pin their tested image.
ALTER TABLE script_tools
    ADD COLUMN version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    ADD COLUMN packages TEXT[] NOT NULL DEFAULT '{}',
    ADD COLUMN tested_runtime_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN candidate_id BIGINT UNIQUE REFERENCES learning_candidates(id);
