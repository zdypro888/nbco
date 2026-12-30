-- Record changes to the task itself. Derive dependency waits from overlapping
-- intervals, so accepting two prerequisites concurrently never needs to lock
-- their common dependants. No changes to task status, claims or revisions.
CREATE TABLE task_flow_spans (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id bigint NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    status text NOT NULL,
    depends_on bigint[] NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    partial boolean NOT NULL DEFAULT false,
    CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE UNIQUE INDEX task_flow_live ON task_flow_spans(task_id) WHERE ended_at IS NULL;
CREATE INDEX task_flow_history ON task_flow_spans(task_id,started_at);
CREATE INDEX task_flow_recent ON task_flow_spans(ended_at) WHERE ended_at IS NOT NULL;

CREATE FUNCTION track_task_flow() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    stamp timestamptz := clock_timestamp();
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.status = OLD.status AND (NEW.depends_on = OLD.depends_on OR
            NEW.status NOT IN ('pending','in_progress')) THEN
            RETURN NEW;
        END IF;
        UPDATE task_flow_spans SET ended_at=greatest(stamp,started_at)
        WHERE task_id=NEW.id AND ended_at IS NULL
        RETURNING ended_at INTO stamp;
    END IF;
    INSERT INTO task_flow_spans(task_id,status,depends_on,started_at)
    VALUES(NEW.id, NEW.status, NEW.depends_on, coalesce(stamp,clock_timestamp()));
    RETURN NEW;
END
$$;
CREATE TRIGGER task_flow_track AFTER INSERT OR UPDATE OF status,depends_on ON tasks
    FOR EACH ROW EXECUTE FUNCTION track_task_flow();

-- The last edit is not a transition timestamp. Only a current submitted
-- revision has an authoritative pre-migration start.
INSERT INTO task_flow_spans(task_id,status,depends_on,started_at,partial)
SELECT id,status,depends_on,
    CASE WHEN status='done' AND submitted_at<=now() THEN submitted_at ELSE now() END,
    NOT (status='done' AND submitted_at IS NOT NULL AND submitted_at<=now())
FROM tasks;
