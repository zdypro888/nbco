-- Keep the domain event time distinct from arrival after a delivery retry.
-- Review messages remain history when the submission has since changed.
ALTER TABLE inbox_messages
    ADD COLUMN event_at timestamptz,
    ADD COLUMN review_revision bigint CHECK (review_revision > 0);
