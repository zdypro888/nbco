-- Preserve the original expense and its audit events. Refunds are positive
-- amounts with an explicit direction, counted on the day the money returns.
ALTER TABLE expenses ADD COLUMN refund_of bigint REFERENCES expenses(id);
ALTER TABLE expenses DROP CONSTRAINT expenses_source_check,
    ADD CHECK (source IN ('text','receipt','manual','refund')),
    ADD CHECK ((refund_of IS NOT NULL) = (source = 'refund')),
    ADD CHECK (refund_of IS NULL OR (refund_of <> id AND status <> 'pending'));
CREATE INDEX expenses_refunds ON expenses(refund_of) WHERE refund_of IS NOT NULL;
CREATE INDEX expenses_pending_owner ON expenses(owner_id, spent_on, id) WHERE status='pending';
ALTER TABLE expense_events DROP CONSTRAINT expense_events_action_check,
    ADD CHECK (action IN ('record','confirm','correct','void','recheck','attach','merge','refund','return'));

-- Keep the original primary file for compatibility. All primary and additional
-- documents share one active namespace, including concurrent submissions.
CREATE TABLE expense_proofs (
    expense_id bigint NOT NULL REFERENCES expenses(id),
    file_id bigint NOT NULL REFERENCES files(id),
    receipt_hash text NOT NULL,
    active boolean NOT NULL DEFAULT true,
    PRIMARY KEY (expense_id, file_id)
);
CREATE UNIQUE INDEX expense_proofs_unique ON expense_proofs(receipt_hash) WHERE active;
CREATE INDEX expense_proofs_file ON expense_proofs(file_id);
INSERT INTO expense_proofs(expense_id,file_id,receipt_hash,active)
    SELECT id,file_id,receipt_hash,status <> 'void' FROM expenses WHERE file_id IS NOT NULL;

CREATE FUNCTION sync_expense_proofs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status='void' THEN
        UPDATE expense_proofs SET active=false WHERE expense_id=NEW.id;
    ELSIF NEW.file_id IS NOT NULL AND (TG_OP='INSERT' OR OLD.file_id IS NULL) THEN
        INSERT INTO expense_proofs(expense_id,file_id,receipt_hash) VALUES(NEW.id,NEW.file_id,NEW.receipt_hash);
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER expense_proofs_sync AFTER INSERT OR UPDATE OF file_id,status ON expenses
    FOR EACH ROW EXECUTE FUNCTION sync_expense_proofs();
