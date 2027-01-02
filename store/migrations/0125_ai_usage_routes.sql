-- Preserve old aggregates without inferring a provider from a model name.
-- A turn may pause several times. Each actual attempt has an execution and
-- at most one separate tool-free rendering. Old binaries keep their defaults.
ALTER TABLE ai_usage
    ADD COLUMN route TEXT NOT NULL DEFAULT 'unknown',
    ADD COLUMN phase TEXT NOT NULL DEFAULT 'legacy',
    ADD COLUMN reason TEXT NOT NULL DEFAULT '',
    ADD COLUMN turn_attempt INTEGER NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX ai_usage_turn_attempt_phase
    ON ai_usage(conversation_turn_id, turn_attempt, phase)
    WHERE conversation_turn_id IS NOT NULL;
DROP INDEX idx_ai_usage_conversation_turn;
