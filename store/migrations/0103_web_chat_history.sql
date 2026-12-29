-- The active-session index cannot page over earlier topics of the same user.
CREATE INDEX idx_conversation_history ON conversation_turns (user_id, channel, id DESC)
    WHERE status = 'completed';
