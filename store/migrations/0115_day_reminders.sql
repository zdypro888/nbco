-- A delay applies only to the visible revision. The underlying object stays
-- authoritative, so new information always puts it back in the queue.
CREATE TABLE day_reminders (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 kind text NOT NULL,
 source_id bigint NOT NULL,
 version bigint NOT NULL,
 remind_at timestamptz NOT NULL,
 retry_at timestamptz NOT NULL DEFAULT now(),
 attempts integer NOT NULL DEFAULT 0,
 UNIQUE(user_id,kind,source_id)
);
CREATE INDEX day_reminders_due ON day_reminders(remind_at);
