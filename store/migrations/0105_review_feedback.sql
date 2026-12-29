-- Only a committed review has an outcome. Older notes and free-form progress
-- remain untyped, even when their text looks like a review.
ALTER TABLE task_progress ADD COLUMN review_outcome text
    CHECK (review_outcome IN ('accepted', 'rejected'));

CREATE INDEX idx_progress_review ON task_progress(task_id, id DESC)
    WHERE review_outcome IS NOT NULL;
