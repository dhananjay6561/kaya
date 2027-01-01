-- migrate:up
CREATE TABLE work_heard (
  chat_id bigint PRIMARY KEY,
  judged_to bigint NOT NULL DEFAULT 0,
  asked int NOT NULL DEFAULT 0 CHECK (asked >= 0),
  asked_on date,
  failing_since timestamptz,
  fails int NOT NULL DEFAULT 0 CHECK (fails >= 0),
  retry_at timestamptz,
  owed int NOT NULL DEFAULT 0 CHECK (owed >= 0),
  told_at timestamptz
);
COMMENT ON TABLE work_heard IS 'How far each chat that belongs to an open task was read for word that the task is done, and what reading it cost today';
COMMENT ON COLUMN work_heard.judged_to IS 'messages.id of the newest message judged or passed over';
COMMENT ON COLUMN work_heard.asked IS 'Calls to the judge for this chat on asked_on';
COMMENT ON COLUMN work_heard.failing_since IS 'Since when the judge gives no answer for this chat; fails is how often in a row';
COMMENT ON COLUMN work_heard.retry_at IS 'When the judge may next be asked for this chat: its calls are spread over the day';
COMMENT ON COLUMN work_heard.owed IS 'Messages passed over unread that DJ has not been told of yet';
COMMENT ON COLUMN work_heard.told_at IS 'When DJ was last told its messages could not be read';

CREATE TABLE work_claims (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  item_id bigint NOT NULL REFERENCES work_items (id) ON DELETE CASCADE,
  message_id bigint NOT NULL,
  chat_id bigint NOT NULL,
  said text NOT NULL CHECK (said IN ('yes', 'maybe')),
  who text NOT NULL CHECK (char_length(who) <= 80),
  place text NOT NULL CHECK (char_length(place) <= 80),
  quote text NOT NULL CHECK (char_length(quote) <= 200),
  said_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  told_at timestamptz,
  UNIQUE (item_id, message_id)
);
COMMENT ON TABLE work_claims IS 'Messages from other people that say, or may say, a task Kaya carries is done. She tells DJ and the task stays open: only his own word closes it';
COMMENT ON COLUMN work_claims.message_id IS 'messages.id, no foreign key: the chat tables belong to the gateway';
COMMENT ON COLUMN work_claims.who IS 'Who wrote it, as DJ is told';
COMMENT ON COLUMN work_claims.place IS 'The chat it was written in, as DJ is told';
COMMENT ON COLUMN work_claims.quote IS 'How it starts, made safe to show';
COMMENT ON COLUMN work_claims.told_at IS 'When DJ was told of it in a line about several; one told by itself has a row in work_messages';
CREATE INDEX work_claims_recent_idx ON work_claims (created_at);

ALTER TABLE work_messages DROP CONSTRAINT work_messages_kind_check;
ALTER TABLE work_messages ADD CONSTRAINT work_messages_kind_check CHECK (kind IN ('taken', 'moved', 'changed', 'withdrawn', 'chase', 'claimed'));
ALTER TABLE work_messages ADD COLUMN claim_id bigint REFERENCES work_claims (id) ON DELETE CASCADE;
ALTER TABLE work_messages ADD CONSTRAINT work_messages_claim_check CHECK ((kind = 'claimed') = (claim_id IS NOT NULL));
COMMENT ON COLUMN work_messages.claim_id IS 'The claim a message of kind claimed tells of';

CREATE FUNCTION ledger_claim() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO ledger (at, kind, what, due_at, ref)
  SELECT NEW.sent_at, 'claim_told', i.goal || ' (' || c.who || ', ' || c.place || ')', i.due_at, i.id
    FROM work_claims c JOIN work_items i ON i.id = c.item_id WHERE c.id = NEW.claim_id;
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_claim AFTER UPDATE OF sent_at ON work_messages FOR EACH ROW
  WHEN (NEW.kind = 'claimed' AND NEW.sent_at IS NOT NULL AND OLD.sent_at IS NULL) EXECUTE FUNCTION ledger_claim();
REVOKE EXECUTE ON FUNCTION ledger_claim() FROM PUBLIC;

CREATE TABLE work_notices (
  kind text PRIMARY KEY CHECK (kind ~ '^[a-z_]{1,32}$'),
  told_at timestamptz NOT NULL
);
COMMENT ON TABLE work_notices IS 'When DJ was last told something Kaya tells only now and then about his tasks, by kind';

GRANT SELECT, INSERT, UPDATE, DELETE ON work_heard, work_claims, work_notices TO kaya_core;

-- migrate:down
DROP TRIGGER ledger_claim ON work_messages;
DROP FUNCTION ledger_claim();
DELETE FROM work_messages WHERE kind = 'claimed';
ALTER TABLE work_messages DROP CONSTRAINT work_messages_claim_check;
ALTER TABLE work_messages DROP COLUMN claim_id;
ALTER TABLE work_messages DROP CONSTRAINT work_messages_kind_check;
ALTER TABLE work_messages ADD CONSTRAINT work_messages_kind_check CHECK (kind IN ('taken', 'moved', 'changed', 'withdrawn', 'chase'));
DROP TABLE work_notices;
DROP TABLE work_claims;
DROP TABLE work_heard;
