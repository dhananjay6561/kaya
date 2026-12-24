-- migrate:up
CREATE TABLE work_items (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  goal text NOT NULL CHECK (btrim(goal) <> '' AND char_length(goal) <= 300),
  next_step text NOT NULL DEFAULT '' CHECK (char_length(next_step) <= 300),
  waits_on text NOT NULL DEFAULT 'owner' CHECK (waits_on IN ('owner', 'kaya')),
  due_at timestamptz,
  due_has_time boolean NOT NULL DEFAULT false,
  due_by_owner boolean NOT NULL DEFAULT false,
  goal_by_owner boolean NOT NULL DEFAULT false,
  state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'done', 'dropped')),
  source_message_id bigint UNIQUE,
  source_chat_id bigint,
  source_goal text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  closed_at timestamptz,
  CHECK ((state = 'open') = (closed_at IS NULL)),
  CHECK (NOT due_has_time OR due_at IS NOT NULL),
  CHECK (source_message_id IS NULL OR source_chat_id IS NOT NULL)
);

COMMENT ON TABLE work_items IS 'Tasks Kaya carries until they are done: made from DJ''s own words, or from someone''s message that gives him something to do by a deadline. The tasks table stays the inbox of everything tagging found';
COMMENT ON COLUMN work_items.goal IS 'What has to be done, one short line';
COMMENT ON COLUMN work_items.next_step IS 'What is still left to do now; empty when it is the goal itself';
COMMENT ON COLUMN work_items.waits_on IS 'Whose move it is: owner is DJ';
COMMENT ON COLUMN work_items.due_at IS 'The deadline; midnight at the start of the day in DJ''s time zone when only the day is known';
COMMENT ON COLUMN work_items.due_by_owner IS 'DJ set the deadline himself, so no message from anyone else moves it';
COMMENT ON COLUMN work_items.goal_by_owner IS 'DJ worded the goal himself, so an edited message does not reword it';
COMMENT ON COLUMN work_items.source_message_id IS 'messages.id of the message it was made from; NULL when DJ asked for it, or made it his own before the message was edited into something else. Not a foreign key: the chat tables belong to the gateway.';
COMMENT ON COLUMN work_items.source_goal IS 'The goal as the message gave it, so a repeat is known after DJ rewords the task';
COMMENT ON COLUMN work_items.source_chat_id IS 'chats.id of the chat it came from; only that chat can change it';

CREATE INDEX work_items_open_idx ON work_items (due_at) WHERE state = 'open';

CREATE TABLE work_links (
  item_id bigint NOT NULL REFERENCES work_items (id) ON DELETE CASCADE,
  kind text NOT NULL CHECK (kind IN ('chat', 'message', 'inbox', 'mail', 'file')),
  ref text NOT NULL CHECK (char_length(ref) BETWEEN 1 AND 64),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (item_id, kind, ref)
);

COMMENT ON TABLE work_links IS 'The chats, messages, mails and files a task belongs to, and its row in the inbox, tasks';
COMMENT ON COLUMN work_links.ref IS 'chats.id, messages.id, tasks.id, the Gmail message id or documents.id';

CREATE TABLE work_messages (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  item_id bigint NOT NULL REFERENCES work_items (id) ON DELETE CASCADE,
  kind text NOT NULL CHECK (kind IN ('taken', 'moved', 'changed', 'withdrawn', 'chase')),
  send_at timestamptz NOT NULL,
  tries int NOT NULL DEFAULT 0,
  text text,
  sent_at timestamptz,
  skipped text,
  CHECK (sent_at IS NULL OR (skipped IS NULL AND text IS NOT NULL))
);

COMMENT ON TABLE work_messages IS 'What Kaya sends DJ about a task on her own, planned ahead: that she took one up from a chat, that its deadline moved or its message was edited, and the chases before the deadline';
COMMENT ON COLUMN work_messages.tries IS 'How often the gateway failed to send it; part of the idempotency key, so each try is a new send';
COMMENT ON COLUMN work_messages.skipped IS 'Why it was never sent (a short code)';

CREATE INDEX work_messages_waiting_idx ON work_messages (send_at) WHERE sent_at IS NULL AND skipped IS NULL;
CREATE INDEX work_messages_sent_idx ON work_messages (sent_at) WHERE sent_at IS NOT NULL;

GRANT SELECT, INSERT, UPDATE, DELETE ON work_items, work_links, work_messages TO kaya_core;

-- migrate:down
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM work_items) THEN
    RAISE EXCEPTION 'work_items holds DJ''s tasks; copy or empty it before rolling back';
  END IF;
END
$$;
DROP TABLE work_messages;
DROP TABLE work_links;
DROP TABLE work_items;
