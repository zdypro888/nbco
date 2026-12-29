-- A manually dismissed review stays closed until a new submission. Other
-- decision kinds retain their original owner/kind/ref identity.
ALTER TABLE decision_items ADD COLUMN review_revision bigint;
UPDATE decision_items d SET review_revision = t.revision
FROM tasks t
WHERE d.kind = 'review' AND d.ref_type = 'task' AND d.ref_id = t.id
  AND t.status = 'done' AND (t.submitted_at IS NULL OR t.submitted_at <= d.updated_at);
CREATE INDEX idx_decision_open_task_ref ON decision_items (ref_id)
    WHERE ref_type = 'task' AND status = 'open';
