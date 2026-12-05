-- migrate:up
ALTER TABLE exchanges
  ADD COLUMN answer_part_wa_ids text[] NOT NULL DEFAULT '{}'
    CHECK (cardinality(answer_part_wa_ids) <= 2 AND array_position(answer_part_wa_ids, NULL) IS NULL);

COMMENT ON COLUMN exchanges.answer_wa_id IS 'WhatsApp id of Kaya''s answer, a message in the same chat; the first one when it went out as a few';
COMMENT ON COLUMN exchanges.answer_part_wa_ids IS 'WhatsApp ids of the rest of the answer, in the order sent, when Kaya sent a long answer as a few short messages; empty for a one-message answer. The answer is all of them, a blank line apart.';

-- migrate:down
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM exchanges WHERE cardinality(answer_part_wa_ids) > 0) THEN
    RAISE EXCEPTION 'exchanges holds answers sent as a few messages; rolling back would cut them short';
  END IF;
END
$$;
ALTER TABLE exchanges DROP COLUMN answer_part_wa_ids;
COMMENT ON COLUMN exchanges.answer_wa_id IS 'WhatsApp id of Kaya''s answer, a message in the same chat';
