-- A personal destination for members who have no bound IM channel.
-- Deleting a source file revokes the download while retaining the message.
CREATE TABLE inbox_messages (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    body        TEXT NOT NULL DEFAULT '',
    task_id     BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    file_id     BIGINT REFERENCES files(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    read_at     TIMESTAMPTZ
);
CREATE INDEX idx_inbox_recent ON inbox_messages (user_id, id DESC);
CREATE INDEX idx_inbox_unread ON inbox_messages (user_id) WHERE read_at IS NULL;
CREATE INDEX idx_inbox_read_at ON inbox_messages (read_at) WHERE read_at IS NOT NULL;
CREATE INDEX idx_inbox_file ON inbox_messages (file_id) WHERE file_id IS NOT NULL;
CREATE INDEX idx_inbox_task ON inbox_messages (task_id) WHERE task_id IS NOT NULL;
