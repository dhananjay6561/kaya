\set ON_ERROR_STOP on
BEGIN;

CREATE FUNCTION pg_temp.expect_error(statement text, expected_state text) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
  EXECUTE statement;
  RAISE EXCEPTION 'expected SQLSTATE % from: %', expected_state, statement;
EXCEPTION
  WHEN OTHERS THEN
    IF SQLSTATE <> expected_state THEN
      RAISE EXCEPTION 'expected SQLSTATE %, got % (%) from: %', expected_state, SQLSTATE, SQLERRM, statement;
    END IF;
END
$$;

DO $$
DECLARE
  dj bigint := contact_id_for(NULL, '919000000000@s.whatsapp.net');
  by_pn bigint := contact_id_for(NULL, '911111111111@s.whatsapp.net');
  by_lid bigint := contact_id_for('100000000000001@lid', NULL);
  pn_chat bigint;
  lid_chat bigint;
  merged bigint;
  n int;
BEGIN
  ASSERT contact_id_for(NULL, '911111111111@s.whatsapp.net') = by_pn, 'the same phone number is the same contact';
  ASSERT by_pn <> by_lid, 'before the mapping is known, the LID and the phone number are separate rows';

  INSERT INTO chats (kind, contact_id) VALUES ('direct', by_pn) RETURNING id INTO pn_chat;
  INSERT INTO chats (kind, contact_id) VALUES ('direct', by_lid) RETURNING id INTO lid_chat;

  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
  VALUES
    (pn_chat, 'TESTMSG1', by_pn, false, now(), 'text', 'hi', 'live'),
    (lid_chat, 'TESTMSG1', by_lid, false, now(), 'text', 'hi', 'history'),
    (pn_chat, 'TESTMSG2', dj, true, now(), 'text', 'hello', 'live'),
    (lid_chat, 'TESTMSG2', dj, true, now(), 'text', 'hello', 'history');
  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source, reply_to_wa_id, reply_to_sender_id)
  VALUES (lid_chat, 'TESTMSG3', dj, true, now(), 'text', 'replying', 'history', 'TESTMSG1', by_lid);
  INSERT INTO reactions (chat_id, target_wa_id, target_sender_id, sender_id, emoji, reacted_at)
  VALUES
    (pn_chat, 'TESTMSG2', dj, by_pn, '👍', now() - interval '1 hour'),
    (lid_chat, 'TESTMSG2', dj, by_lid, '❤️', now());

  merged := contact_id_for('100000000000001@lid', '911111111111@s.whatsapp.net');
  ASSERT merged = by_pn, 'merging keeps the older row';

  SELECT count(*) INTO n FROM contacts WHERE id IN (by_pn, by_lid);
  ASSERT n = 1, 'the LID row is folded into the phone-number row';
  PERFORM 1 FROM contacts
  WHERE id = merged AND lid = '100000000000001@lid' AND pn = '911111111111@s.whatsapp.net';
  ASSERT FOUND, 'the merged contact has both addresses';

  SELECT count(*) INTO n FROM chats WHERE contact_id = merged;
  ASSERT n = 1, 'the two spellings of one DM are one chat';
  SELECT count(*) INTO n FROM messages WHERE wa_id IN ('TESTMSG1', 'TESTMSG2', 'TESTMSG3');
  ASSERT n = 3, 'one message delivered under both spellings is stored once';
  SELECT count(*) INTO n FROM messages WHERE wa_id = 'TESTMSG3' AND reply_to_sender_id = merged;
  ASSERT n = 1, 'replies point at the merged contact';
  SELECT count(*) INTO n FROM reactions WHERE target_wa_id = 'TESTMSG2';
  ASSERT n = 1, 'one sender has one reaction per message after the merge';
  PERFORM 1 FROM reactions WHERE target_wa_id = 'TESTMSG2' AND emoji = '❤️';
  ASSERT FOUND, 'the newest reaction wins';

  ASSERT contact_id_for('100000000000001@lid', NULL) = merged, 'the LID now finds the merged contact';
END
$$;

DO $$
DECLARE
  old_owner bigint := contact_id_for('100000000000003@lid', '913333333333@s.whatsapp.net');
  other bigint := contact_id_for('100000000000004@lid', NULL);
  new_owner bigint;
  pn_only bigint;
  n int;
BEGIN
  new_owner := contact_id_for('100000000000009@lid', '913333333333@s.whatsapp.net');
  ASSERT new_owner NOT IN (old_owner, other), 'a recycled number goes to the account that has it now';
  PERFORM 1 FROM contacts WHERE id = old_owner AND lid = '100000000000003@lid' AND pn IS NULL;
  ASSERT FOUND, 'the previous owner keeps its LID and loses the number';
  ASSERT contact_id_for(NULL, '913333333333@s.whatsapp.net') = new_owner, 'the number now finds the new owner';

  ASSERT contact_id_for('100000000000003@lid', '915555555555@s.whatsapp.net') = old_owner,
    'an account that changed its number stays the same contact';
  PERFORM 1 FROM contacts WHERE id = old_owner AND pn = '915555555555@s.whatsapp.net';
  ASSERT FOUND, 'the new number is recorded';

  ASSERT contact_id_for('100000000000004@lid', '915555555555@s.whatsapp.net') = other,
    'a number that moved to another account follows it';
  PERFORM 1 FROM contacts WHERE id = old_owner AND pn IS NULL;
  ASSERT FOUND, 'the account it moved from loses it';

  pn_only := contact_id_for(NULL, '916666666666@s.whatsapp.net');
  ASSERT contact_id_for('100000000000004@lid', '916666666666@s.whatsapp.net') = LEAST(other, pn_only),
    'a phone-only row for an account''s new number is folded into the account';
  SELECT count(*) INTO n FROM contacts WHERE id IN (other, pn_only);
  ASSERT n = 1, 'the two rows became one';
  PERFORM 1 FROM contacts
  WHERE lid = '100000000000004@lid' AND pn = '916666666666@s.whatsapp.net';
  ASSERT FOUND, 'the account has its current number';

  PERFORM pg_temp.expect_error(format('SELECT merge_contacts(%s, %s)', old_owner, new_owner), '23505');
  PERFORM contact_id_for('100000000000010@lid', NULL, '13135550009@bot');
  PERFORM pg_temp.expect_error(
    $q$SELECT contact_id_for('100000000000011@lid', NULL, '13135550009@bot')$q$, '23505');
  PERFORM pg_temp.expect_error($q$SELECT contact_id_for(NULL, NULL)$q$, '22023');
END
$$;

DO $$
DECLARE
  by_pn bigint := contact_id_for(NULL, '917777777777@s.whatsapp.net');
  by_lid bigint := contact_id_for('100000000000007@lid', NULL);
  pn_chat bigint;
  lid_chat bigint;
  merged bigint;
  n int;
BEGIN
  INSERT INTO chats (kind, contact_id) VALUES ('direct', by_pn) RETURNING id INTO pn_chat;
  INSERT INTO chats (kind, contact_id) VALUES ('direct', by_lid) RETURNING id INTO lid_chat;
  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
  VALUES
    (pn_chat, 'TESTREVOKE', by_pn, false, now(), 'text', 'secret', 'history'),
    (lid_chat, 'TESTREVOKE', by_lid, false, now(), 'text', 'secret', 'live'),
    (pn_chat, 'TESTEDIT', by_pn, false, now(), 'text', 'first', 'history'),
    (lid_chat, 'TESTEDIT', by_lid, false, now(), 'text', 'first', 'live'),
    (pn_chat, 'TESTBOTH', by_pn, false, now(), 'text', 'same', 'history'),
    (lid_chat, 'TESTBOTH', by_pn, false, now(), 'text', 'same', 'live'),
    (lid_chat, 'TESTBOTH', by_lid, false, now(), 'text', 'same', 'live'),
    (pn_chat, 'TESTREVOKEKEPT', by_pn, false, now(), 'text', 'secret', 'history'),
    (lid_chat, 'TESTREVOKEKEPT', by_lid, false, now(), 'text', 'secret', 'live'),
    (pn_chat, 'TESTEDITKEPT', by_pn, false, now(), 'text', 'first', 'history'),
    (lid_chat, 'TESTEDITKEPT', by_lid, false, now(), 'text', 'first', 'live');
  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source, reply_to_wa_id, reply_to_sender_id)
  VALUES (lid_chat, 'TESTREPLY', by_lid, false, now(), 'text', 'yes', 'live', 'TESTEDIT', by_lid);
  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
  VALUES (pn_chat, 'TESTREPLY', by_pn, false, now(), 'text', 'yes', 'history');
  UPDATE messages SET body = NULL, deleted_at = now() WHERE wa_id = 'TESTREVOKE' AND sender_id = by_lid;
  UPDATE messages SET body = 'second', edited_at = now() WHERE wa_id = 'TESTEDIT' AND sender_id = by_lid;
  UPDATE messages SET body = NULL, deleted_at = now() WHERE wa_id = 'TESTREVOKEKEPT' AND sender_id = by_pn;
  UPDATE messages SET body = 'second', edited_at = now() WHERE wa_id = 'TESTEDITKEPT' AND sender_id = by_pn;

  merged := contact_id_for('100000000000007@lid', '917777777777@s.whatsapp.net');

  SELECT count(*) INTO n FROM messages
  WHERE wa_id IN ('TESTREVOKE', 'TESTEDIT', 'TESTBOTH', 'TESTREVOKEKEPT', 'TESTEDITKEPT');
  ASSERT n = 5, 'every spelling of a message becomes one row, even when one chat held several';
  PERFORM 1 FROM messages WHERE wa_id = 'TESTREVOKE' AND deleted_at IS NOT NULL AND body IS NULL;
  ASSERT FOUND, 'a revoke on either copy survives the merge';
  PERFORM 1 FROM messages WHERE wa_id = 'TESTEDIT' AND edited_at IS NOT NULL AND body = 'second';
  ASSERT FOUND, 'the latest edit on either copy survives the merge';
  PERFORM 1 FROM messages WHERE wa_id = 'TESTREVOKEKEPT' AND deleted_at IS NOT NULL AND body IS NULL;
  ASSERT FOUND, 'a revoke on the copy that is kept survives the merge';
  PERFORM 1 FROM messages WHERE wa_id = 'TESTEDITKEPT' AND edited_at IS NOT NULL AND body = 'second';
  ASSERT FOUND, 'an edit on the copy that is kept survives the merge';
  PERFORM 1 FROM messages
  WHERE wa_id = 'TESTREPLY' AND reply_to_wa_id = 'TESTEDIT' AND reply_to_sender_id = merged;
  ASSERT FOUND, 'a reply link on either copy survives the merge';
  SELECT count(*) INTO n FROM messages
  WHERE wa_id IN ('TESTREVOKE', 'TESTEDIT', 'TESTBOTH') AND (sender_id <> merged OR chat_id NOT IN (pn_chat, lid_chat));
  ASSERT n = 0, 'survivors point at the merged contact';
END
$$;

DO $$
DECLARE
  dj bigint := contact_id_for(NULL, '919000000000@s.whatsapp.net');
  bot bigint := contact_id_for(NULL, NULL, '13135550002@bot');
  hosted bigint := contact_id_for('200000000000001@hosted.lid', '914444444444@hosted');
  grp bigint;
  n int;
BEGIN
  ASSERT bot IS NOT NULL AND hosted IS NOT NULL, 'bots and hosted accounts are contacts too';
  INSERT INTO chats (kind, jid, name) VALUES ('group', '120363000000000000@g.us', 'Test group') RETURNING id INTO grp;
  INSERT INTO chats (kind, jid) VALUES ('group', '911111111111-1600000000@g.us');
  INSERT INTO chats (kind, jid) VALUES ('broadcast', 'status@broadcast');
  INSERT INTO chats (kind, jid) VALUES ('newsletter', '120363111111111111@newsletter');

  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
  VALUES (grp, 'TESTGRP1', dj, true, now(), 'image', 'live');
  INSERT INTO reactions (chat_id, target_wa_id, target_sender_id, sender_id, emoji, reacted_at)
  VALUES (grp, 'TESTGRP1', dj, bot, '😂', now());

  UPDATE chats SET name = 'Renamed', updated_at = '2000-01-01' WHERE id = grp;
  PERFORM 1 FROM chats WHERE id = grp AND updated_at = now();
  ASSERT FOUND, 'updates set updated_at to now';

  DELETE FROM chats WHERE id = grp;
  SELECT count(*) INTO n FROM messages WHERE wa_id = 'TESTGRP1';
  ASSERT n = 0, 'deleting a chat deletes its messages';
  SELECT count(*) INTO n FROM reactions WHERE target_wa_id = 'TESTGRP1';
  ASSERT n = 0, 'deleting a chat deletes its reactions';
END
$$;

DO $$
DECLARE
  dj bigint := contact_id_for(NULL, '919000000000@s.whatsapp.net');
  chat bigint;
BEGIN
  INSERT INTO chats (kind, jid) VALUES ('group', '120363222222222222@g.us') RETURNING id INTO chat;

  PERFORM pg_temp.expect_error($q$INSERT INTO contacts (pn) VALUES ('911111111111:12@s.whatsapp.net')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO contacts (lid) VALUES ('100000000000001:3@lid')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO contacts (pn) VALUES ('100000000000001@lid')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO contacts (lid) VALUES ('a@b')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO contacts (pn) VALUES (' 91 1@s.whatsapp.net')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO contacts (saved_name) VALUES ('nobody')$q$, '23514');

  PERFORM pg_temp.expect_error($q$INSERT INTO chats (kind) VALUES ('direct')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO chats (kind, jid) VALUES ('group', '911111111111@s.whatsapp.net')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO chats (kind, jid) VALUES ('group', 'a@b')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO chats (kind, jid) VALUES ('channel', '1@newsletter')$q$, '23514');
  PERFORM pg_temp.expect_error(
    format($q$INSERT INTO chats (kind, contact_id, jid) VALUES ('direct', %s, '1@g.us')$q$, dj), '23514');

  PERFORM pg_temp.expect_error(format($q$INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
    VALUES (-1, 'X', %s, false, now(), 'text', 'live')$q$, dj), '23503');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
    VALUES (%s, 'X', %s, false, now(), 'gif', 'live')$q$, chat, dj), '23514');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
    VALUES (%s, 'X', %s, false, now(), 'text', 'import')$q$, chat, dj), '23514');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
    VALUES (%s, '', %s, false, now(), 'text', 'live')$q$, chat, dj), '23514');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
    VALUES (%s, 'has space', %s, false, now(), 'text', 'live')$q$, chat, dj), '23514');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO messages (chat_id, wa_id, sender_id, from_me, kind, source)
    VALUES (%s, 'X', %s, false, 'text', 'live')$q$, chat, dj), '23502');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source, reply_to_wa_id)
    VALUES (%s, 'X', %s, false, now(), 'text', 'live', 'Y')$q$, chat, dj), '23514');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO reactions (chat_id, target_wa_id, target_sender_id, sender_id, emoji, reacted_at)
    VALUES (%s, 'X', %s, %s, '', now())$q$, chat, dj, dj), '23514');
END
$$;

DO $$
DECLARE
  ok_id uuid := 'a3bb189e-8bf9-4888-9912-ace4e6543002';
  n int;
BEGIN
  INSERT INTO gateway_events (id, type, payload)
  VALUES (ok_id, 'connection.state', jsonb_build_object('id', ok_id, 'type', 'connection.state'));
  PERFORM 1 FROM gateway_events WHERE id = ok_id AND state = 'pending' AND finished_at IS NULL;
  ASSERT FOUND, 'a new event is pending';

  UPDATE gateway_events SET state = 'handled', finished_at = now() WHERE id = ok_id;
  PERFORM pg_temp.expect_error(format($q$UPDATE gateway_events SET state = 'dead', finished_at = now() WHERE id = %L$q$, ok_id), '23514');

  PERFORM pg_temp.expect_error($q$INSERT INTO gateway_events (id, type, payload) VALUES
    ('a3bb189e-8bf9-4888-9912-ace4e6543003', 'message.stored', '{"id": "a3bb189e-8bf9-4888-9912-ace4e6543004", "type": "message.stored"}')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO gateway_events (id, type, payload) VALUES
    ('a3bb189e-8bf9-4888-9912-ace4e6543005', 'message.stored', '{"id": "a3bb189e-8bf9-4888-9912-ace4e6543005", "type": "history.synced"}')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO gateway_events (id, type, payload) VALUES
    ('a3bb189e-8bf9-4888-9912-ace4e6543006', 'message.read', '{"id": "a3bb189e-8bf9-4888-9912-ace4e6543006", "type": "message.read"}')$q$, '23514');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO gateway_events (id, type, payload) VALUES (%L, 'connection.state', %L)$q$,
    ok_id, jsonb_build_object('id', ok_id, 'type', 'connection.state')), '23505');

  SELECT count(*) INTO n FROM gateway_events;
  ASSERT n = 1, 'only the valid event was stored';
END
$$;

DO $$
DECLARE
  t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['contacts', 'chats', 'messages', 'reactions'] LOOP
    ASSERT has_table_privilege('kaya_gateway', t, 'SELECT, INSERT, UPDATE, DELETE'), 'the gateway writes ' || t;
    ASSERT has_table_privilege('kaya_core', t, 'SELECT'), 'core reads ' || t;
    ASSERT NOT has_table_privilege('kaya_core', t, 'INSERT')
      AND NOT has_table_privilege('kaya_core', t, 'UPDATE')
      AND NOT has_table_privilege('kaya_core', t, 'DELETE'), 'core never writes ' || t;
  END LOOP;

  ASSERT has_table_privilege('kaya_gateway', 'gateway_events', 'INSERT'), 'the gateway adds events';
  ASSERT NOT has_table_privilege('kaya_gateway', 'gateway_events', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'gateway_events', 'UPDATE')
    AND NOT has_table_privilege('kaya_gateway', 'gateway_events', 'DELETE'), 'the gateway only adds events';
  ASSERT has_table_privilege('kaya_core', 'gateway_events', 'SELECT, UPDATE, DELETE'), 'core consumes events';
  ASSERT NOT has_table_privilege('kaya_core', 'gateway_events', 'INSERT'), 'core never adds events';

  FOREACH t IN ARRAY ARRAY['ingest_dead', 'history_jobs', 'pending_changes', 'media_keys', 'media_requests'] LOOP
    ASSERT has_table_privilege('kaya_gateway', t, 'SELECT, INSERT, UPDATE, DELETE'), 'the gateway owns ' || t;
    ASSERT NOT has_table_privilege('kaya_core', t, 'SELECT')
      AND NOT has_table_privilege('kaya_core', t, 'INSERT')
      AND NOT has_table_privilege('kaya_core', t, 'UPDATE')
      AND NOT has_table_privilege('kaya_core', t, 'DELETE'), 'core cannot touch ' || t;
  END LOOP;

  ASSERT has_table_privilege('kaya_core', 'send_requests', 'SELECT'), 'core reads what became of its requests';
  ASSERT has_column_privilege('kaya_core', 'send_requests', 'payload', 'INSERT')
    AND NOT has_column_privilege('kaya_core', 'send_requests', 'state', 'INSERT')
    AND NOT has_column_privilege('kaya_core', 'send_requests', 'wa_id', 'INSERT'), 'core adds requests but cannot choose their state';
  ASSERT NOT has_any_column_privilege('kaya_core', 'send_requests', 'UPDATE')
    AND NOT has_table_privilege('kaya_core', 'send_requests', 'DELETE'), 'core never changes a request once made';
  ASSERT has_table_privilege('kaya_gateway', 'send_requests', 'SELECT, DELETE'), 'the gateway consumes requests';
  ASSERT has_column_privilege('kaya_gateway', 'send_requests', 'state', 'UPDATE')
    AND NOT has_column_privilege('kaya_gateway', 'send_requests', 'payload', 'UPDATE')
    AND NOT has_column_privilege('kaya_gateway', 'send_requests', 'expires_at', 'UPDATE'), 'the gateway records outcomes but cannot rewrite a request';
  ASSERT NOT has_any_column_privilege('kaya_gateway', 'send_requests', 'INSERT'), 'the gateway never makes requests';
  ASSERT has_table_privilege('kaya_core', 'connection_state', 'SELECT, INSERT, UPDATE'), 'core keeps the connection state';
  ASSERT NOT has_table_privilege('kaya_gateway', 'connection_state', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'connection_state', 'INSERT')
    AND NOT has_table_privilege('kaya_gateway', 'connection_state', 'UPDATE'), 'the gateway cannot touch core''s copy of the state';

  ASSERT has_table_privilege('kaya_core', 'commands', 'SELECT, INSERT, UPDATE, DELETE'), 'core owns its command inbox';
  ASSERT has_table_privilege('kaya_core', 'pause_state', 'SELECT, UPDATE'), 'core reads and flips the pause';
  ASSERT has_table_privilege('kaya_core', 'exchanges', 'SELECT, INSERT, UPDATE, DELETE'), 'core owns its conversation memory';
  ASSERT NOT has_table_privilege('kaya_gateway', 'exchanges', 'SELECT'), 'the gateway cannot read the conversation memory';
  ASSERT has_table_privilege('kaya_core', 'chunks', 'SELECT, INSERT, UPDATE, DELETE')
    AND has_table_privilege('kaya_core', 'message_chunks', 'SELECT, INSERT, UPDATE, DELETE'), 'core owns the search index';
  ASSERT NOT has_table_privilege('kaya_gateway', 'chunks', 'SELECT'), 'the gateway cannot read the search index';
  ASSERT has_table_privilege('kaya_core', 'facts', 'SELECT, INSERT, UPDATE, DELETE'), 'core owns the facts about DJ';
  ASSERT has_table_privilege('kaya_core', 'message_tags', 'SELECT, INSERT, UPDATE, DELETE')
    AND has_table_privilege('kaya_core', 'tasks', 'SELECT, INSERT, UPDATE, DELETE'), 'core owns tags and tasks';
  ASSERT has_table_privilege('kaya_core', 'tagging', 'SELECT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'tagging', 'INSERT')
    AND NOT has_table_privilege('kaya_core', 'tagging', 'DELETE'), 'core moves tagging''s state but cannot add or remove it';
  ASSERT NOT has_table_privilege('kaya_gateway', 'tasks', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'message_tags', 'SELECT'), 'the gateway cannot read tags or tasks';
  ASSERT has_table_privilege('kaya_core', 'alerts', 'SELECT, INSERT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'alerts', 'DELETE'), 'core queues and sends alerts but keeps them';
  ASSERT has_table_privilege('kaya_core', 'alerting', 'SELECT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'alerting', 'INSERT'), 'core switches alerts but cannot add the switch';
  ASSERT NOT has_table_privilege('kaya_gateway', 'alerts', 'SELECT'), 'the gateway cannot read alerts';
  ASSERT has_table_privilege('kaya_core', 'pending_actions', 'SELECT, INSERT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'pending_actions', 'DELETE'), 'core proposes and settles actions but keeps them';
  ASSERT has_table_privilege('kaya_core', 'jobs', 'SELECT, INSERT, UPDATE')
    AND has_table_privilege('kaya_core', 'job_runs', 'SELECT, INSERT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'jobs', 'DELETE'), 'core schedules and fires jobs but keeps them';
  ASSERT NOT has_table_privilege('kaya_gateway', 'jobs', 'SELECT'), 'the gateway cannot read jobs';
  ASSERT has_table_privilege('kaya_core', 'transcripts', 'SELECT, INSERT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'transcripts', 'DELETE'), 'core keeps transcripts';
  ASSERT has_table_privilege('kaya_core', 'documents', 'SELECT, INSERT, DELETE')
    AND has_table_privilege('kaya_core', 'document_chunks', 'SELECT, INSERT, DELETE')
    AND NOT has_table_privilege('kaya_core', 'documents', 'UPDATE')
    AND NOT has_table_privilege('kaya_core', 'document_chunks', 'UPDATE'), 'core keeps documents and never rewrites one';
  ASSERT has_column_privilege('kaya_core', 'media_requests', 'message_id', 'SELECT')
    AND NOT has_column_privilege('kaya_core', 'media_requests', 'attempts', 'SELECT')
    AND NOT has_table_privilege('kaya_core', 'media_requests', 'DELETE'), 'core sees which files are queued, nothing more';
  ASSERT has_table_privilege('kaya_core', 'document_reading', 'SELECT')
    AND NOT has_table_privilege('kaya_core', 'document_reading', 'UPDATE'), 'core cannot move where reading photos started';
  ASSERT NOT has_table_privilege('kaya_gateway', 'documents', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'document_chunks', 'SELECT'), 'the gateway cannot read documents';
  ASSERT has_column_privilege('kaya_core', 'media_requests', 'message_id', 'INSERT')
    AND NOT has_table_privilege('kaya_core', 'media_requests', 'DELETE')
    AND NOT has_table_privilege('kaya_core', 'media_keys', 'SELECT'), 'core asks for files but never sees their keys';
  ASSERT has_table_privilege('kaya_core', 'ledger', 'SELECT')
    AND NOT has_table_privilege('kaya_core', 'ledger', 'INSERT') AND NOT has_table_privilege('kaya_core', 'ledger', 'UPDATE')
    AND NOT has_table_privilege('kaya_core', 'ledger', 'DELETE') AND NOT has_table_privilege('kaya_core', 'ledger', 'TRUNCATE')
    AND NOT has_table_privilege('kaya_gateway', 'ledger', 'INSERT'), 'only the triggers write the record of what Kaya did';
  ASSERT NOT EXISTS (SELECT 1 FROM pg_proc p, unnest(ARRAY['kaya_core', 'kaya_gateway']) r
    WHERE p.pronamespace = 'public'::regnamespace AND p.prosecdef AND p.proname LIKE 'ledger\_%' AND has_function_privilege(r, p.oid, 'EXECUTE')),
    'no service may call a function that writes the record';
  ASSERT has_table_privilege('kaya_gateway', 'pending_actions', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'pending_actions', 'UPDATE')
    AND NOT has_table_privilege('kaya_gateway', 'pending_actions', 'INSERT'), 'the gateway checks actions but cannot confirm one';
  ASSERT has_table_privilege('kaya_core', 'fact_learning', 'SELECT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'fact_learning', 'INSERT')
    AND NOT has_table_privilege('kaya_core', 'fact_learning', 'DELETE'), 'core moves the learning cursor but cannot add or remove it';
  ASSERT NOT has_table_privilege('kaya_gateway', 'facts', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'fact_learning', 'SELECT'), 'the gateway cannot read the facts';
  ASSERT has_table_privilege('kaya_core', 'google_accounts', 'SELECT, INSERT, UPDATE, DELETE')
    AND NOT has_table_privilege('kaya_gateway', 'google_accounts', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'google_links', 'SELECT'), 'only core reads Google tokens and links';
  ASSERT has_table_privilege('kaya_core', 'chat_learning', 'SELECT, UPDATE')
    AND NOT has_table_privilege('kaya_core', 'chat_learning', 'INSERT')
    AND NOT has_table_privilege('kaya_core', 'chat_learning', 'DELETE')
    AND NOT has_table_privilege('kaya_gateway', 'chat_learning', 'SELECT'), 'core moves learning from chats but cannot add it, and the gateway cannot read the note';
  ASSERT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'messages_body_search_idx'), 'message text has a keyword index';
  ASSERT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'contacts_name_trgm_idx')
    AND EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'chats_name_trgm_idx'), 'names have trigram indexes';
  ASSERT NOT has_table_privilege('kaya_core', 'pause_state', 'INSERT')
    AND NOT has_table_privilege('kaya_core', 'pause_state', 'DELETE'), 'core cannot add or remove the pause row';
  ASSERT NOT has_table_privilege('kaya_gateway', 'pause_state', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'pause_state', 'UPDATE'), 'the gateway cannot see or change the pause';
  ASSERT NOT has_table_privilege('kaya_gateway', 'commands', 'SELECT')
    AND NOT has_table_privilege('kaya_gateway', 'commands', 'INSERT')
    AND NOT has_table_privilege('kaya_gateway', 'commands', 'UPDATE')
    AND NOT has_table_privilege('kaya_gateway', 'commands', 'DELETE'), 'the gateway cannot add or see commands';

  ASSERT has_table_privilege('kaya_gateway', 'media', 'SELECT, INSERT, UPDATE, DELETE'), 'the gateway writes media';
  ASSERT has_table_privilege('kaya_core', 'media', 'SELECT'), 'core reads media';
  ASSERT NOT has_table_privilege('kaya_core', 'media', 'INSERT')
    AND NOT has_table_privilege('kaya_core', 'media', 'UPDATE')
    AND NOT has_table_privilege('kaya_core', 'media', 'DELETE'), 'core never writes media';

  ASSERT has_schema_privilege('kaya_gateway', 'whatsmeow', 'CREATE, USAGE'), 'the gateway owns the whatsmeow schema';
  ASSERT NOT has_schema_privilege('kaya_core', 'whatsmeow', 'USAGE'), 'core cannot look inside the whatsmeow schema';
  ASSERT NOT has_schema_privilege('kaya_gateway', 'public', 'CREATE')
    AND NOT has_schema_privilege('kaya_core', 'public', 'CREATE'), 'services create nothing in public';

  ASSERT has_function_privilege('kaya_gateway', 'contact_id_for(text, text, text)', 'EXECUTE');
  ASSERT NOT has_function_privilege('kaya_core', 'contact_id_for(text, text, text)', 'EXECUTE');
  ASSERT NOT has_function_privilege('kaya_core', 'merge_contacts(bigint, bigint)', 'EXECUTE');
END
$$;

SET LOCAL ROLE kaya_gateway;
DO $$
DECLARE
  by_pn bigint := contact_id_for(NULL, '918888888888@s.whatsapp.net');
  by_lid bigint := contact_id_for('100000000000088@lid', NULL);
  chat bigint;
  msg bigint;
  event_id uuid := 'a3bb189e-8bf9-4888-9912-ace4e6543099';
BEGIN
  INSERT INTO chats (kind, contact_id) VALUES ('direct', by_lid) RETURNING id INTO chat;
  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, body, source)
  VALUES (chat, 'TESTROLE1', by_lid, false, now(), 'text', 'hi', 'live') RETURNING id INTO msg;
  ASSERT contact_id_for('100000000000088@lid', '918888888888@s.whatsapp.net') = by_pn, 'the gateway role can merge contacts';
  INSERT INTO gateway_events (id, type, payload)
  VALUES (event_id, 'message.stored', jsonb_build_object('id', event_id, 'type', 'message.stored'));
  INSERT INTO ingest_dead (wa_id, error_code) VALUES ('TESTROLE2', '23514');
  CREATE TABLE whatsmeow.whatsmeow_probe (id int);
  DROP TABLE whatsmeow.whatsmeow_probe;
  PERFORM pg_temp.expect_error('SELECT count(*) FROM gateway_events', '42501');
  PERFORM pg_temp.expect_error('CREATE TABLE public.sneaky (id int)', '42501');
END
$$;

SET LOCAL ROLE kaya_core;
DO $$
DECLARE
  n int;
BEGIN
  SELECT count(*) INTO n FROM messages WHERE wa_id = 'TESTROLE1';
  ASSERT n = 1, 'core reads what the gateway stored';
  UPDATE gateway_events SET state = 'handled', finished_at = now() WHERE id = 'a3bb189e-8bf9-4888-9912-ace4e6543099';
  ASSERT FOUND, 'core marks events handled';
  PERFORM pg_temp.expect_error($q$UPDATE messages SET body = 'changed' WHERE wa_id = 'TESTROLE1'$q$, '42501');
  PERFORM pg_temp.expect_error($q$INSERT INTO contacts (pn) VALUES ('917000000000@s.whatsapp.net')$q$, '42501');
  PERFORM pg_temp.expect_error($q$SELECT contact_id_for(NULL, '917000000000@s.whatsapp.net')$q$, '42501');
  PERFORM pg_temp.expect_error('SELECT count(*) FROM ingest_dead', '42501');
  PERFORM pg_temp.expect_error('CREATE TABLE whatsmeow.sneaky (id int)', '42501');
  PERFORM pg_temp.expect_error($q$INSERT INTO gateway_events (id, type, payload) VALUES
    ('a3bb189e-8bf9-4888-9912-ace4e6543098', 'send.result', '{"id": "a3bb189e-8bf9-4888-9912-ace4e6543098", "type": "send.result"}')$q$, '42501');
END
$$;
RESET ROLE;

DO $$
DECLARE
  job bigint;
BEGIN
  INSERT INTO history_jobs (wa_id, notification, sync_type) VALUES ('TESTHIST1', '\x01', 'RECENT') RETURNING id INTO job;
  PERFORM pg_temp.expect_error($q$INSERT INTO history_jobs (wa_id, notification, sync_type) VALUES ('TESTHIST1', '\x01', 'RECENT')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO history_jobs (wa_id, sync_type) VALUES ('TESTHIST2', 'RECENT')$q$, '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE history_jobs SET state = 'stored' WHERE id = %s$q$, job), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE history_jobs SET state = 'paused', notification = NULL WHERE id = %s$q$, job), '23514');
  UPDATE history_jobs SET state = 'stored', notification = NULL WHERE id = job;
  UPDATE history_jobs SET state = 'done' WHERE id = job;
END
$$;

DO $$
DECLARE
  dj bigint := contact_id_for(NULL, '919000000000@s.whatsapp.net');
  chat bigint;
  msg bigint;
  sha text := repeat('ab', 32);
BEGIN
  INSERT INTO chats (kind, jid) VALUES ('group', '120363333333333333@g.us') RETURNING id INTO chat;
  INSERT INTO messages (chat_id, wa_id, sender_id, from_me, sent_at, kind, source)
  VALUES (chat, 'TESTMEDIA1', dj, true, now(), 'voice', 'live') RETURNING id INTO msg;

  INSERT INTO media (message_id, mime_type, size_bytes, duration_s, sha256) VALUES (msg, 'audio/ogg', 4096, 7, sha);
  INSERT INTO media_keys (message_id, media_key, direct_path, file_enc_sha256, media_type) VALUES (msg, '\x01', '/v/t62/x', '\x02', 'audio');
  INSERT INTO media_requests (message_id) VALUES (msg);

  PERFORM pg_temp.expect_error(format($q$UPDATE media SET state = 'stored' WHERE message_id = %s$q$, msg), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE media SET state = 'gone' WHERE message_id = %s$q$, msg), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE media SET sha256 = 'ABC' WHERE message_id = %s$q$, msg), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE media_keys SET media_type = 'sticker' WHERE message_id = %s$q$, msg), '23514');
  PERFORM pg_temp.expect_error(format($q$INSERT INTO media_requests (message_id) VALUES (%s)$q$, msg), '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO media_requests (message_id) VALUES (-1)$q$, '23503');
  UPDATE media SET state = 'stored', stored_at = now() WHERE message_id = msg;

  DELETE FROM messages WHERE id = msg;
  PERFORM 1 FROM media_keys WHERE message_id = msg;
  ASSERT NOT FOUND, 'deleting a message deletes its media, keys and requests';
  PERFORM 1 FROM media_requests WHERE message_id = msg;
  ASSERT NOT FOUND;
END
$$;

SET LOCAL ROLE kaya_core;
DO $$
DECLARE
  req uuid := 'b3bb189e-8bf9-4888-9912-ace4e6543001';
  due timestamptz := '2026-11-23T10:00:00Z';
BEGIN
  INSERT INTO send_requests (id, payload, expires_at)
  VALUES (req, jsonb_build_object('id', req, 'expires_at', '2026-11-23T10:00:00Z'), due);
  PERFORM 1 FROM send_requests WHERE id = req AND state = 'pending' AND wa_id IS NULL AND finished_at IS NULL;
  ASSERT FOUND, 'core adds a request, and it is pending';

  PERFORM pg_temp.expect_error(format($q$INSERT INTO send_requests (id, payload, expires_at) VALUES (%L, %L, %L)$q$,
    req, jsonb_build_object('id', req, 'expires_at', '2026-11-23T10:00:00Z'), due), '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO send_requests (id, payload, expires_at) VALUES
    ('b3bb189e-8bf9-4888-9912-ace4e6543002', '{"id": "b3bb189e-8bf9-4888-9912-ace4e6543003", "expires_at": "2026-11-23T10:00:00Z"}', '2026-11-23T10:00:00Z')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO send_requests (id, payload, expires_at) VALUES
    ('b3bb189e-8bf9-4888-9912-ace4e6543002', '{"expires_at": "2026-11-23T10:00:00Z"}', '2026-11-23T10:00:00Z')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO send_requests (id, payload, expires_at) VALUES
    ('b3bb189e-8bf9-4888-9912-ace4e6543002', '{"id": "b3bb189e-8bf9-4888-9912-ace4e6543002", "expires_at": "2026-11-23T10:00:00Z"}', '2030-01-01T00:00:00Z')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO send_requests (id, payload, expires_at) VALUES
    ('b3bb189e-8bf9-4888-9912-ace4e6543002', '{"id": "b3bb189e-8bf9-4888-9912-ace4e6543002"}', '2026-11-23T10:00:00Z')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO send_requests (id, payload, expires_at) VALUES
    ('b3bb189e-8bf9-4888-9912-ace4e6543002', '{"id": "b3bb189e-8bf9-4888-9912-ace4e6543002", "expires_at": "infinity"}', 'infinity')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO send_requests (id, payload, expires_at, state, wa_id) VALUES
    ('b3bb189e-8bf9-4888-9912-ace4e6543002', '{"id": "b3bb189e-8bf9-4888-9912-ace4e6543002", "expires_at": "2026-11-23T10:00:00Z"}', '2026-11-23T10:00:00Z', 'sent', 'FORGED')$q$, '42501');
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'sending', wa_id = 'FORGED' WHERE id = %L$q$, req), '42501');
  PERFORM pg_temp.expect_error(format($q$DELETE FROM send_requests WHERE id = %L$q$, req), '42501');

  INSERT INTO connection_state (state, own_jid, occurred_at) VALUES ('connected', '919000000000@s.whatsapp.net', now());
  UPDATE connection_state SET state = 'disconnected', reason = 'connection lost, reconnecting', occurred_at = now();
  PERFORM pg_temp.expect_error($q$INSERT INTO connection_state (state, occurred_at) VALUES ('connected', now())$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO connection_state (only_row, state, occurred_at) VALUES (false, 'connected', now())$q$, '23514');
  PERFORM pg_temp.expect_error($q$UPDATE connection_state SET state = 'sleeping'$q$, '23514');
END
$$;

SET LOCAL ROLE kaya_gateway;
DO $$
DECLARE
  req uuid := 'b3bb189e-8bf9-4888-9912-ace4e6543001';
BEGIN
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'sending' WHERE id = %L$q$, req), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'sent', wa_id = '3EB0TEST' WHERE id = %L$q$, req), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'failed', finished_at = now() WHERE id = %L$q$, req), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'queued' WHERE id = %L$q$, req), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET payload = '{}' WHERE id = %L$q$, req), '42501');
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET expires_at = now() + interval '1 year' WHERE id = %L$q$, req), '42501');
  PERFORM pg_temp.expect_error($q$INSERT INTO send_requests (id, payload, expires_at) VALUES
    ('b3bb189e-8bf9-4888-9912-ace4e6543009', '{"id": "b3bb189e-8bf9-4888-9912-ace4e6543009", "expires_at": "2026-11-23T10:00:00Z"}', '2026-11-23T10:00:00Z')$q$, '42501');
  PERFORM pg_temp.expect_error('SELECT count(*) FROM connection_state', '42501');

  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'sent', wa_id = '3EB0TEST', finished_at = now() WHERE id = %L$q$, req), '23514');
  UPDATE send_requests SET state = 'sending', wa_id = '3EB0TEST' WHERE id = req;
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'pending', wa_id = NULL WHERE id = %L$q$, req), '23514');
  UPDATE send_requests SET state = 'sent', finished_at = now() WHERE id = req;
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET state = 'failed', error = 'outcome_unknown' WHERE id = %L$q$, req), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE send_requests SET wa_id = '3EB0OTHER' WHERE id = %L$q$, req), '23514');
  DELETE FROM send_requests WHERE id = req;
  ASSERT FOUND, 'the gateway removes finished requests';
END
$$;
RESET ROLE;

SET LOCAL ROLE kaya_core;
DO $$
DECLARE
  cmd bigint;
BEGIN
  INSERT INTO commands (message_id, wa_id, sent_at) VALUES (900001, '3EB0COMMAND', now()) RETURNING id INTO cmd;
  PERFORM 1 FROM commands WHERE id = cmd AND state = 'pending' AND attempts = 0 AND finished_at IS NULL;
  ASSERT FOUND, 'a new command is pending';
  PERFORM 1 FROM commands WHERE id = cmd AND NOT urgent;
  ASSERT FOUND, 'a command is not urgent unless core says so';
  PERFORM pg_temp.expect_error($q$INSERT INTO commands (message_id, wa_id, sent_at) VALUES (900001, '3EB0AGAIN', now())$q$, '23505');
  INSERT INTO commands (message_id, wa_id, sent_at) VALUES (900001, '3EB0AGAIN', now()) ON CONFLICT (message_id) DO NOTHING;
  PERFORM pg_temp.expect_error(format($q$UPDATE commands SET state = 'done' WHERE id = %s$q$, cmd), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE commands SET state = 'failed', finished_at = now() WHERE id = %s$q$, cmd), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE commands SET state = 'running' WHERE id = %s$q$, cmd), '23514');
  PERFORM pg_temp.expect_error(format($q$UPDATE commands SET attempts = -1 WHERE id = %s$q$, cmd), '23514');
  UPDATE commands SET attempts = attempts + 1 WHERE id = cmd;
  UPDATE commands SET state = 'failed', error = 'handler_failed', finished_at = now() WHERE id = cmd;
  DELETE FROM commands WHERE id = cmd;
END
$$;

SET LOCAL ROLE kaya_gateway;
DO $$
BEGIN
  PERFORM pg_temp.expect_error('SELECT count(*) FROM commands', '42501');
  PERFORM pg_temp.expect_error($q$INSERT INTO commands (message_id, wa_id, sent_at) VALUES (900002, '3EB0FORGED', now())$q$, '42501');
END
$$;
RESET ROLE;

DO $$
BEGIN
  PERFORM 1 FROM pause_state WHERE paused_at IS NULL;
  ASSERT FOUND, 'Kaya starts running, not paused';
  PERFORM pg_temp.expect_error('INSERT INTO pause_state DEFAULT VALUES', '23505');
  PERFORM pg_temp.expect_error('INSERT INTO pause_state (only_row) VALUES (false)', '23514');
  UPDATE pause_state SET paused_at = now(), changed_by = '3EB0PAUSE', changed_at = now();
  INSERT INTO exchanges (question_message_id, answer_wa_id) VALUES (900100, '3EB0ANSWER');
  PERFORM pg_temp.expect_error($q$INSERT INTO exchanges (question_message_id, answer_wa_id) VALUES (900100, '3EB0AGAIN')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO exchanges (question_message_id) VALUES (900101)$q$, '23502');
  INSERT INTO exchanges (question_message_id, answer_wa_id, answer_part_wa_ids) VALUES (900102, '3EB0FIRST', '{3EB0SECOND,3EB0THIRD}');
  PERFORM pg_temp.expect_error($q$INSERT INTO exchanges (question_message_id, answer_wa_id, answer_part_wa_ids) VALUES (900103, '3EB0A', '{3EB0B,3EB0C,3EB0D}')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO exchanges (question_message_id, answer_wa_id, answer_part_wa_ids) VALUES (900104, '3EB0A', ARRAY[NULL]::text[])$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO exchanges (question_message_id, answer_wa_id, answer_part_wa_ids) VALUES (900105, '3EB0A', NULL)$q$, '23502');
  PERFORM 1 FROM exchanges WHERE question_message_id = 900102 AND NOT from_others;
  ASSERT FOUND, 'a new exchange counts as not drawn from other people''s text unless core says so';
  PERFORM 1 FROM fact_learning WHERE exchange_id = 0;
  ASSERT FOUND, 'learning starts before the first exchange';
  PERFORM pg_temp.expect_error('INSERT INTO fact_learning DEFAULT VALUES', '23505');
  PERFORM pg_temp.expect_error('INSERT INTO fact_learning (id) VALUES (2)', '23514');
  INSERT INTO google_accounts (subject, email, refresh_token, scopes) VALUES ('1001', 'dev@example.com', decode(repeat('ab', 40), 'hex'), '{openid,email}');
  PERFORM pg_temp.expect_error($q$INSERT INTO google_accounts (subject, email, refresh_token, scopes) VALUES ('1001', 'renamed@example.com', decode(repeat('ab', 40), 'hex'), '{openid}')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO google_accounts (subject, email, refresh_token, scopes) VALUES ('2000', 'dev@example.com', decode(repeat('ab', 40), 'hex'), '{openid}')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO google_accounts (subject, email, refresh_token, scopes) VALUES ('2001', 'Dev@Example.com', decode(repeat('ab', 40), 'hex'), '{openid}')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO google_accounts (subject, email, refresh_token, scopes) VALUES ('2002', 'short@example.com', decode('abcd', 'hex'), '{openid}')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO google_accounts (subject, email, refresh_token, scopes) VALUES ('2003', 'none@example.com', decode(repeat('ab', 40), 'hex'), '{}')$q$, '23514');
  INSERT INTO google_links (state, verifier, expires_at) VALUES (repeat('s', 43), repeat('v', 43), now() + interval '10 minutes');
  PERFORM pg_temp.expect_error($q$INSERT INTO google_links (state, verifier, expires_at) VALUES (repeat('t', 43), repeat('v', 43), now() + interval '2 hours')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO google_links (state, verifier, expires_at) VALUES ('short', repeat('v', 43), now() + interval '10 minutes')$q$, '23514');
  PERFORM 1 FROM chat_learning WHERE message_id = 0 AND lately = '';
  ASSERT FOUND, 'learning from chats starts before the first message, with no note';
  PERFORM pg_temp.expect_error('INSERT INTO chat_learning DEFAULT VALUES', '23505');
  PERFORM pg_temp.expect_error($q$UPDATE chat_learning SET lately = 'Fever since Saturday'$q$, '23514');
  PERFORM pg_temp.expect_error($q$UPDATE chat_learning SET lately = repeat('x', 601), lately_through = now()$q$, '23514');
  INSERT INTO facts (body, source) VALUES ('Works at Keploy', 'told');
  PERFORM pg_temp.expect_error($q$INSERT INTO facts (body, source) VALUES ('works at KEPLOY', 'learned')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO facts (body, source) VALUES ('  ', 'told')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO facts (body, source) VALUES ('x', 'guessed')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO facts (body, source) VALUES (repeat('x', 501), 'told')$q$, '23514');
  PERFORM 1 FROM tagging WHERE started_after >= 0;
  ASSERT FOUND, 'tagging knows where it starts';
  PERFORM pg_temp.expect_error('INSERT INTO tagging (started_after) VALUES (0)', '23505');
  INSERT INTO message_tags (message_id, tags) VALUES (900200, ARRAY['important', 'task']);
  PERFORM pg_temp.expect_error($q$INSERT INTO message_tags (message_id, tags) VALUES (900201, ARRAY['spam'])$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO message_tags (message_id, tags, skipped) VALUES (900202, ARRAY['ignore'], 'bad_json')$q$, '23514');
  INSERT INTO tasks (message_id, chat_id, kind, title) VALUES (900200, 1, 'task', 'Send the deck');
  PERFORM pg_temp.expect_error($q$INSERT INTO tasks (message_id, chat_id, kind, title) VALUES (900200, 1, 'task', 'again')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO tasks (message_id, chat_id, kind, title, state) VALUES (900203, 1, 'task', 'x', 'done')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO tasks (message_id, chat_id, kind, title, due_has_time) VALUES (900204, 1, 'reminder', 'x', true)$q$, '23514');
  PERFORM 1 FROM alerting WHERE enabled;
  ASSERT FOUND, 'alerts start switched on';
  PERFORM pg_temp.expect_error('INSERT INTO alerting (enabled) VALUES (false)', '23505');
  INSERT INTO alerts (message_id, chat_id, note) VALUES (900200, 1, 'Rahul needs the deck tonight');
  PERFORM pg_temp.expect_error($q$INSERT INTO alerts (message_id, chat_id, note) VALUES (900200, 1, 'again')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO alerts (chat_id, note) VALUES (1, 'about nothing')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO alerts (message_id, task_id, chat_id, note) VALUES (900205, 1, 1, 'both')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO alerts (message_id, chat_id, note) VALUES (900206, 1, ' ')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO alerts (message_id, chat_id, note, sent_at) VALUES (900207, 1, 'x', now())$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO alerts (task_id, chat_id, note) VALUES (1, 1, 'reminder without its time')$q$, '23514');
  INSERT INTO jobs (text, local_time, next_at) VALUES ('Call Rahul', '18:00', now() + interval '1 hour');
  INSERT INTO transcripts (message_id, state, text) VALUES (900300, 'done', 'kal milte hain');
  PERFORM pg_temp.expect_error($q$INSERT INTO transcripts (message_id, state) VALUES (900301, 'failed')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO transcripts (message_id, state, error) VALUES (900302, 'done', 'x')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO jobs (text, local_time, next_at) VALUES ('x', '25:00', now())$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO jobs (text, local_time, next_at, state) VALUES ('x', '10:00', now(), 'done')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO jobs (text, local_time, next_at, weekdays) VALUES ('x', '10:00', now(), '{1}')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO jobs (text, local_time, next_at, repeat) VALUES ('x', '10:00', now(), 'yearly')$q$, '23514');
  INSERT INTO pending_actions (kind, target_jid, summary, payload, expires_at)
    VALUES ('send_message', '918888888888@s.whatsapp.net', 'Send Rahul: running late', '{}', now() + interval '10 minutes');
  PERFORM pg_temp.expect_error($q$INSERT INTO pending_actions (kind, target_jid, summary, payload, expires_at)
    VALUES ('send_message', 'status@broadcast', 'x', '{}', now() + interval '10 minutes')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO pending_actions (kind, target_jid, summary, payload, expires_at)
    VALUES ('send_message', '918888888888@s.whatsapp.net', 'x', '{}', now() + interval '2 hours')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO pending_actions (kind, target_jid, summary, payload, expires_at, state)
    VALUES ('send_message', '918888888888@s.whatsapp.net', 'x', '{}', now() + interval '10 minutes', 'confirmed')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO pending_actions (kind, target_jid, summary, payload, expires_at, state)
    VALUES ('send_message', '918888888888@s.whatsapp.net', 'never shown', '{}', now() + interval '10 minutes', 'pending')$q$, '23514');
  INSERT INTO alerts (task_id, due_at, chat_id, note) VALUES (1, now(), 1, 'Call soon');
  PERFORM pg_temp.expect_error($q$INSERT INTO alerts (task_id, due_at, chat_id, note) SELECT 2, due_at, 1, 'same time again' FROM alerts WHERE task_id = 1$q$, '23505');
  INSERT INTO chunks (chat_id, first_sent_at, last_sent_at, message_count, text_hash, model, embedding)
  VALUES (1, now(), now(), 1, 'h', 'm', array_fill(0.1, ARRAY[1024])::halfvec(1024));
  INSERT INTO chunks (chat_id, first_sent_at, last_sent_at, message_count, text_hash, model, skipped)
  VALUES (1, now(), now(), 1, 'h', 'm', 'rejected');
  PERFORM pg_temp.expect_error($q$INSERT INTO chunks (chat_id, first_sent_at, last_sent_at, message_count, text_hash, model, embedding) VALUES (1, now(), now(), 1, 'h', 'm', array_fill(0.1, ARRAY[3])::halfvec)$q$, '22000');
  PERFORM pg_temp.expect_error($q$INSERT INTO chunks (chat_id, first_sent_at, last_sent_at, message_count, text_hash, model, embedding) VALUES (1, now(), now(), 0, 'h', 'm', array_fill(0.1, ARRAY[1024])::halfvec(1024))$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO chunks (chat_id, first_sent_at, last_sent_at, message_count, text_hash, model) VALUES (1, now(), now(), 1, 'h', 'm')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO chunks (chat_id, first_sent_at, last_sent_at, message_count, text_hash, model, embedding, skipped) VALUES (1, now(), now(), 1, 'h', 'm', array_fill(0.1, ARRAY[1024])::halfvec(1024), 'x')$q$, '23514');
  INSERT INTO message_chunks (message_id, chunk_id, message_updated_at) SELECT 900200, max(id), now() FROM chunks;
  PERFORM pg_temp.expect_error($q$INSERT INTO message_chunks (message_id, chunk_id, message_updated_at) SELECT 900200, max(id), now() FROM chunks$q$, '23505');
  DELETE FROM chunks;
  PERFORM 1 FROM message_chunks WHERE message_id = 900200;
  ASSERT NOT FOUND, 'removing a chunk frees its messages to be indexed again';
  INSERT INTO documents (source, message_id, state, kind, method, pages, pages_read, truncated, text)
    VALUES ('chat', 900400, 'done', 'pdf', 'text_layer', 1, 1, false, 'Venue: Hall 3');
  INSERT INTO documents (source, message_id, state, error) VALUES ('chat', 900401, 'failed', 'file_expired');
  INSERT INTO documents (source, mail_account, mail_id, part, name, state, kind, method, pages, pages_read, truncated)
    VALUES ('mail', 'me@example.com', '18c2f0a1b2', 0, 'admit.pdf', 'done', 'image', 'ocr', 1, 1, false);
  PERFORM pg_temp.expect_error($q$INSERT INTO documents (source, message_id, state, error) VALUES ('chat', 900400, 'failed', 'x')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO documents (source, mail_account, mail_id, part, state, error) VALUES ('mail', 'me@example.com', '18c2f0a1b2', 0, 'failed', 'x')$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO documents (source, state, error) VALUES ('chat', 'failed', 'x')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO documents (source, message_id, mail_id, state, error) VALUES ('mail', 900402, 'abcdef', 'failed', 'x')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO documents (source, message_id, state) VALUES ('chat', 900403, 'failed')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO documents (source, message_id, state, text) VALUES ('chat', 900404, 'done', 'no kind')$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO documents (source, mail_account, mail_id, part, state, error) VALUES ('mail', 'me@example.com', 'not/an/id', 0, 'failed', 'x')$q$, '23514');
  INSERT INTO document_chunks (document_id, seq, text, model, embedding)
    SELECT id, 0, 'Venue: Hall 3', 'm', array_fill(0.1, ARRAY[1024])::halfvec(1024) FROM documents WHERE message_id = 900400;
  PERFORM pg_temp.expect_error($q$INSERT INTO document_chunks (document_id, seq, text, model, skipped) SELECT id, 0, 'again', 'm', 'x' FROM documents WHERE message_id = 900400$q$, '23505');
  PERFORM pg_temp.expect_error($q$INSERT INTO document_chunks (document_id, seq, text, model) SELECT id, 1, 'no vector', 'm' FROM documents WHERE message_id = 900400$q$, '23514');
  PERFORM pg_temp.expect_error($q$INSERT INTO document_chunks (document_id, seq, text, model, skipped) SELECT id, 1, '', 'm', 'x' FROM documents WHERE message_id = 900400$q$, '23514');
  DELETE FROM documents WHERE message_id = 900400;
  PERFORM 1 FROM document_chunks;
  ASSERT NOT FOUND, 'a document''s pieces go with it';
END
$$;

ROLLBACK;
\echo schema tests passed
