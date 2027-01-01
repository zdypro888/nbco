-- Latest input actually reviewed for one item in a recurring job. The
-- occurrence links to the durable outcome. A new month is not new evidence.
CREATE TABLE automation_item_reviews (
    automation_key TEXT NOT NULL,
    subject_id BIGINT NOT NULL,
    item_id BIGINT NOT NULL CHECK (item_id > 0),
    input_version TEXT NOT NULL CHECK (input_version <> ''),
    occurrence_key TEXT NOT NULL,
    PRIMARY KEY (automation_key, subject_id, item_id),
    FOREIGN KEY (automation_key, occurrence_key, subject_id)
        REFERENCES automation_runs (automation_key, occurrence_key, subject_id) ON DELETE CASCADE
);
