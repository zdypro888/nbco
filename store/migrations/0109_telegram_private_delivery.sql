-- Telegram reachability belongs to the bot + private conversation. It must
-- not change the user's opt-ins or follow a user who relinks another chat.
CREATE TABLE telegram_private_delivery (
    bot_id      BIGINT NOT NULL CHECK (bot_id > 0),
    chat_id     BIGINT NOT NULL CHECK (chat_id > 0),
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    blocked     BOOLEAN NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    update_id   BIGINT NOT NULL CHECK (update_id >= 0),
    PRIMARY KEY (bot_id, chat_id)
);
CREATE INDEX telegram_private_delivery_user_idx ON telegram_private_delivery(user_id);

-- Old transport receipts alone cannot identify a bot. Seed only a completed
-- private block event confirmed by a recent explicit refusal, with no later
-- successful delivery, unblock event or incoming private message.
WITH membership AS (
    SELECT update_id, payload->'my_chat_member' AS m
    FROM telegram_inbound_updates
    WHERE status = 'done' AND update_id > 0 AND payload#>>'{my_chat_member,chat,type}' = 'private'
), latest AS (
    SELECT DISTINCT ON (bot_id, chat_id) bot_id, chat_id, event_time, update_id, status
    FROM (
        SELECT m#>>'{new_chat_member,user,id}' AS bot_id, m#>>'{chat,id}' AS chat_id,
               m#>>'{new_chat_member,status}' AS status, m->>'date' AS event_time, update_id
        FROM membership
        WHERE m#>>'{new_chat_member,user,is_bot}' = 'true'
          AND m#>>'{from,id}' = m#>>'{chat,id}'
          AND m#>>'{new_chat_member,user,id}' ~ '^[1-9][0-9]{0,15}$'
          AND m#>>'{chat,id}' ~ '^[1-9][0-9]{0,15}$'
          AND m->>'date' ~ '^[1-9][0-9]{9}$'
    ) events
    ORDER BY bot_id, chat_id, event_time DESC, update_id DESC
), receipts AS (
    SELECT DISTINCT ON (chat_id) chat_id, status, updated_at
    FROM telegram_delivery_parts
    WHERE chat_id > 0 AND updated_at >= now() - interval '30 days'
      AND (status = 'delivered' OR
           (status = 'failed' AND last_error ILIKE '%Forbidden: bot was blocked by the user%'))
    ORDER BY chat_id, updated_at DESC, status ASC
)
INSERT INTO telegram_private_delivery (bot_id, chat_id, user_id, blocked, observed_at, update_id)
SELECT l.bot_id::bigint, r.chat_id, i.user_id, true, r.updated_at, 0
FROM latest l
JOIN identities i ON i.provider = 'telegram' AND i.external_id = l.chat_id AND i.chat_ref = l.chat_id
JOIN receipts r ON r.chat_id::text = l.chat_id
WHERE l.status = 'kicked' AND r.status = 'failed' AND r.updated_at >= to_timestamp(l.event_time::bigint)
  AND NOT EXISTS (
    SELECT 1 FROM telegram_inbound_updates t
    WHERE t.payload#>>'{message,chat,type}' = 'private'
      AND t.payload#>>'{message,chat,id}' = l.chat_id
      AND t.payload#>>'{message,from,id}' = l.chat_id
      AND (t.payload#>>'{message,date}', t.update_id) > (l.event_time, l.update_id)
  );
