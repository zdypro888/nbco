-- Matching policy belongs to the reviewed version. Existing releases keep
-- their local phrase matching, even after a rollback and re-publication.
ALTER TABLE worker_practice_versions
    ADD COLUMN semantic_match BOOLEAN NOT NULL DEFAULT FALSE
    CHECK (NOT semantic_match OR version > 0);
