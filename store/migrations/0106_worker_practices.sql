-- A project playbook is never global semantic memory. Its draft is tied to
-- the exact accepted delivery. Only an explicit admin decision can deploy it.
CREATE TABLE worker_practices (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id        BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    task_kind         TEXT NOT NULL,
    source_review_id  BIGINT NOT NULL UNIQUE REFERENCES task_progress(id) ON DELETE CASCADE,
    source_attempt_id BIGINT NOT NULL UNIQUE REFERENCES worker_run_attempts(id) ON DELETE CASCADE,
    feedback_id       BIGINT REFERENCES task_progress(id) ON DELETE SET NULL,
    status            TEXT NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending','rejected','merged','active','compare','paused')),
    version           INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    revision          BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_by        BIGINT REFERENCES users(id),
    note              TEXT NOT NULL DEFAULT '',
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((version = 0) = (status IN ('pending','rejected','merged')))
);
CREATE INDEX worker_practices_available ON worker_practices(project_id, task_kind)
    WHERE status IN ('active', 'compare');
CREATE INDEX worker_practices_queue ON worker_practices(status, updated_at DESC, id DESC);

-- The content schema version and the human-reviewed release number are
-- independent. Rollback copies a previous release into a new numbered row.
CREATE TABLE worker_practice_versions (
    practice_id BIGINT NOT NULL REFERENCES worker_practices(id) ON DELETE CASCADE,
    version     INTEGER NOT NULL CHECK (version >= 0),
    content     TEXT NOT NULL CHECK (nbco_valid_skill_content(content)),
    mode        TEXT NOT NULL CHECK (mode IN ('pending','active','compare')),
    source_draft_id BIGINT UNIQUE REFERENCES worker_practices(id) ON DELETE SET NULL,
    restored_from INTEGER CHECK (restored_from > 0 AND restored_from < version),
    author_id   BIGINT NOT NULL REFERENCES users(id),
    note        TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (practice_id, version),
    CHECK ((version = 0) = (mode = 'pending')),
    CHECK (source_draft_id IS NULL OR (source_draft_id <> practice_id AND version > 0 AND restored_from IS NULL))
);

-- One first-review sample per task. Claim retries stay in the same arm.
-- A nullable self-report is independent of delivery and formal acceptance.
CREATE TABLE worker_practice_trials (
    task_id     BIGINT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    practice_id BIGINT NOT NULL,
    version     INTEGER NOT NULL CHECK (version > 0),
    arm         TEXT NOT NULL CHECK (arm IN ('direct','treatment','control')),
    attempt_id  BIGINT NOT NULL UNIQUE REFERENCES worker_run_attempts(id) ON DELETE CASCADE,
    builtin     BOOLEAN NOT NULL DEFAULT false,
    used        BOOLEAN,
    review_id   BIGINT UNIQUE REFERENCES task_progress(id) ON DELETE CASCADE,
    assigned_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (practice_id, version)
        REFERENCES worker_practice_versions(practice_id, version) ON DELETE CASCADE,
    CHECK (arm <> 'control' OR used IS NULL)
);
CREATE INDEX worker_practice_results ON worker_practice_trials(practice_id, version, arm);

-- External CLIs may report only a supervisor call. Count usage in comparisons
-- only for attempts that ran the built-in agent through the hub.
ALTER TABLE ai_usage ADD COLUMN worker_attempt_id BIGINT
    REFERENCES worker_run_attempts(id) ON DELETE SET NULL;
CREATE INDEX ai_usage_worker_attempt ON ai_usage(worker_attempt_id) WHERE worker_attempt_id IS NOT NULL;
