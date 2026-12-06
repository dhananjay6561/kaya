-- migrate:up
CREATE TABLE chat_learning (
  id smallint PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  message_id bigint NOT NULL DEFAULT 0 CHECK (message_id >= 0),
  usage_day date,
  usage_tokens int NOT NULL DEFAULT 0 CHECK (usage_tokens >= 0),
  lately text NOT NULL DEFAULT '' CHECK (char_length(lately) <= 600),
  lately_through timestamptz,
  updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK (lately = '' OR lately_through IS NOT NULL)
);

COMMENT ON TABLE chat_learning IS 'Learning from what DJ types in his own chats: one row, moved in the same transaction as the facts and the note a batch gave, so no message is read twice';
COMMENT ON COLUMN chat_learning.message_id IS 'messages.id of the last of his messages read; zero before the first';
COMMENT ON COLUMN chat_learning.usage_day IS 'The day in DJ''s time zone that usage_tokens counts';
COMMENT ON COLUMN chat_learning.lately IS 'What is going on with him lately, a few lines the heavy model rewrites from each batch; empty until the first';
COMMENT ON COLUMN chat_learning.lately_through IS 'When the newest message the note was written from was sent; an old note is not shown';

INSERT INTO chat_learning DEFAULT VALUES;

GRANT SELECT, UPDATE ON chat_learning TO kaya_core;

COMMENT ON COLUMN facts.message_id IS 'messages.id of the /remember command, the question, or the message of DJ''s own in any chat it was learned from. Not a foreign key: the chat tables belong to the gateway.';

-- migrate:down
COMMENT ON COLUMN facts.message_id IS 'messages.id of the /remember command or the question it was learned from. Not a foreign key: the chat tables belong to the gateway.';
DROP TABLE chat_learning;
