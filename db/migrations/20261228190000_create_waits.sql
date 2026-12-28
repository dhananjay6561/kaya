-- migrate:up
CREATE TABLE waits (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  item_id bigint REFERENCES work_items (id) ON DELETE SET NULL,
  kind text NOT NULL CHECK (kind IN ('mail', 'message')),
  who text NOT NULL DEFAULT '' CHECK (char_length(who) <= 100),
  chat_id bigint,
  about text NOT NULL DEFAULT '' CHECK (char_length(about) <= 200),
  every boolean NOT NULL DEFAULT false,
  state text NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting', 'met', 'stopped', 'expired')),
  until timestamptz NOT NULL,
  checked_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  ended_at timestamptz,
  CHECK ((kind = 'message') = (chat_id IS NOT NULL)),
  CHECK (kind = 'message' OR who <> '' OR about <> ''),
  CHECK ((state = 'waiting') = (ended_at IS NULL))
);

COMMENT ON TABLE waits IS 'What DJ asked Kaya to watch for: a mail or a WhatsApp message, to tell him of when it comes';
COMMENT ON COLUMN waits.item_id IS 'The task it is for, so he is asked whether that is done; NULL for none';
COMMENT ON COLUMN waits.who IS 'Who it is to come from, in his words';
COMMENT ON COLUMN waits.chat_id IS 'chats.id, for a message. Not a foreign key: the chat tables belong to the gateway.';
COMMENT ON COLUMN waits.about IS 'What it is to be about; empty for anything from them';
COMMENT ON COLUMN waits.every IS 'true to tell him each time, false for the first one only';
COMMENT ON COLUMN waits.until IS 'When Kaya stops watching, and says so';
COMMENT ON COLUMN waits.checked_at IS 'Everything that came before this has been looked at';

CREATE INDEX waits_waiting_idx ON waits (kind) WHERE state = 'waiting';

CREATE TABLE wait_news (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  wait_id bigint NOT NULL REFERENCES waits (id) ON DELETE CASCADE,
  kind text NOT NULL CHECK (kind IN ('came', 'maybe', 'other', 'expired')),
  ref text NOT NULL CHECK (char_length(ref) BETWEEN 1 AND 400),
  line text NOT NULL DEFAULT '',
  send_at timestamptz NOT NULL,
  tries int NOT NULL DEFAULT 0,
  text text,
  sent_at timestamptz,
  skipped text,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (wait_id, ref)
);

COMMENT ON TABLE wait_news IS 'What came for each wait, once each, and whether DJ was told';
COMMENT ON COLUMN wait_news.kind IS 'came: what he waits for; maybe: the model could not be asked; other: from them but about something else, never told; expired: nothing more is watched for';
COMMENT ON COLUMN wait_news.ref IS 'The account and Gmail message id, messages.id, or expired';
COMMENT ON COLUMN wait_news.line IS 'Who it is from and how it starts, as he is told';

CREATE INDEX wait_news_unsent_idx ON wait_news (send_at) WHERE sent_at IS NULL AND skipped IS NULL;
CREATE INDEX wait_news_sent_idx ON wait_news (sent_at) WHERE sent_at IS NOT NULL;

GRANT SELECT, INSERT, UPDATE ON waits, wait_news TO kaya_core;

-- migrate:down
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM waits) THEN
    RAISE EXCEPTION 'waits holds what DJ asked Kaya to watch for; copy or empty it before rolling back';
  END IF;
END
$$;
DROP TABLE wait_news;
DROP TABLE waits;
