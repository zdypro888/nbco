-- A missing review means pending. Acknowledging a follow-up does not
-- complete a task. Never grant task participants access to the group via
-- work_evidence.task_id, or keep a second copy of the group text.
CREATE TABLE telegram_followup_reviews (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    evidence_id BIGINT NOT NULL REFERENCES work_evidence(id) ON DELETE CASCADE,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    outcome     TEXT NOT NULL CHECK (outcome IN ('link','handled','ignore')),
    task_id     BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    reviewed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (outcome = 'link' OR task_id IS NULL),
    UNIQUE (evidence_id, user_id)
);

CREATE INDEX idx_telegram_followup_candidates ON work_evidence (created_by, event_at DESC, id DESC)
    WHERE source_type = 'telegram_group_analysis' AND status = 'observed'
      AND (kind = 'risk' OR metadata @> '{"follow_up":true}');
