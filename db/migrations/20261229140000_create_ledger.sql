-- migrate:up
CREATE TABLE ledger (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  at timestamptz NOT NULL DEFAULT now(),
  kind text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]{0,63}$'),
  what text NOT NULL CHECK (char_length(what) <= 1000),
  due_at timestamptz,
  outcome text NOT NULL DEFAULT 'done' CHECK (outcome IN ('done', 'failed', 'unsure', 'declined', 'unanswered')),
  result text NOT NULL DEFAULT '',
  action_id uuid UNIQUE,
  ref bigint,
  CHECK ((action_id IS NULL) <> (ref IS NULL)),
  CHECK (action_id IS NOT NULL OR outcome = 'done')
);
COMMENT ON TABLE ledger IS 'Everything Kaya did, or was asked to do and did not. Triggers write it with the change itself; no service may write it, so nothing a model says can end up here';
COMMENT ON COLUMN ledger.kind IS 'The kind of the pending action, or what was done to a reminder, a task or a watch';
COMMENT ON COLUMN ledger.what IS 'What DJ was asked to approve, or what the reminder, task or watch says';
COMMENT ON COLUMN ledger.due_at IS 'When the reminder goes off, or the task is due';
COMMENT ON COLUMN ledger.outcome IS 'unsure: he said yes and it began, but how it ended was never recorded; declined: he said no; unanswered: he never answered';
COMMENT ON COLUMN ledger.ref IS 'jobs.id, work_items.id, waits.id or alerts.id, by kind; kept when that row is gone';
CREATE INDEX ledger_at_idx ON ledger (at DESC);

CREATE FUNCTION ledger_outcome(state text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE state WHEN 'done' THEN 'done' WHEN 'failed' THEN 'failed' WHEN 'confirmed' THEN 'unsure' WHEN 'declined' THEN 'declined' ELSE 'unanswered' END
$$;

CREATE FUNCTION ledger_wait(kind text, who text, about text, every boolean) RETURNS text LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN every THEN 'every ' ELSE 'a ' END || CASE kind WHEN 'mail' THEN 'mail' ELSE 'WhatsApp message' END
    || CASE WHEN who <> '' THEN ' from ' || who ELSE '' END || CASE WHEN about <> '' THEN ' about ' || about ELSE '' END
$$;

CREATE FUNCTION ledger_repeat(repeat text, every int) RETURNS text LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN repeat = 'none' THEN '' WHEN every = 1 OR repeat = 'weekdays' THEN ' (' || repeat || ')'
    ELSE ' (every ' || every || CASE repeat WHEN 'hourly' THEN ' hours' WHEN 'daily' THEN ' days' WHEN 'weekly' THEN ' weeks' ELSE ' months' END || ')' END
$$;

CREATE FUNCTION ledger_action() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO ledger (at, kind, what, outcome, result, action_id)
  VALUES (coalesce(NEW.decided_at, NEW.shown_at), NEW.kind, NEW.summary, ledger_outcome(NEW.state), coalesce(NEW.result, ''), NEW.id)
  ON CONFLICT (action_id) DO UPDATE SET outcome = excluded.outcome, result = excluded.result WHERE ledger.outcome = 'unsure';
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_action AFTER UPDATE OF state ON pending_actions FOR EACH ROW
  WHEN (NEW.state IS DISTINCT FROM OLD.state AND NEW.state NOT IN ('draft', 'pending') AND NEW.shown_at IS NOT NULL)
  EXECUTE FUNCTION ledger_action();

CREATE FUNCTION ledger_job() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  repeats text := ledger_repeat(NEW.repeat, NEW.every);
BEGIN
  IF TG_OP = 'INSERT' THEN
    INSERT INTO ledger (kind, what, due_at, ref) VALUES ('reminder_set', NEW.text || repeats, NEW.next_at, NEW.id);
  ELSIF NEW.state = 'cancelled' AND OLD.state <> 'cancelled' THEN
    INSERT INTO ledger (kind, what, due_at, ref) VALUES ('reminder_cancelled', NEW.text || repeats, OLD.next_at, NEW.id);
  END IF;
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_job AFTER INSERT OR UPDATE OF state ON jobs FOR EACH ROW EXECUTE FUNCTION ledger_job();

CREATE FUNCTION ledger_job_run() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.sent_at IS NOT NULL AND (TG_OP = 'INSERT' OR OLD.sent_at IS NULL) THEN
    INSERT INTO ledger (at, kind, what, ref) SELECT NEW.sent_at, 'reminder_sent', text, id FROM jobs WHERE id = NEW.job_id;
  END IF;
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_job_run AFTER INSERT OR UPDATE OF sent_at ON job_runs FOR EACH ROW EXECUTE FUNCTION ledger_job_run();

CREATE FUNCTION ledger_work() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  did text;
BEGIN
  IF TG_OP = 'INSERT' THEN
    did := CASE WHEN NEW.source_message_id IS NULL THEN 'task_added' ELSE 'task_taken' END;
  ELSIF NEW.state <> OLD.state THEN
    did := CASE NEW.state WHEN 'done' THEN 'task_done' WHEN 'dropped' THEN 'task_dropped' ELSE 'task_changed' END;
  ELSIF (NEW.goal, NEW.next_step, NEW.waits_on, NEW.due_at) IS DISTINCT FROM (OLD.goal, OLD.next_step, OLD.waits_on, OLD.due_at) THEN
    did := 'task_changed';
  ELSE
    RETURN NULL;
  END IF;
  INSERT INTO ledger (kind, what, due_at, ref)
  VALUES (did, NEW.goal || CASE WHEN NEW.next_step <> '' AND NEW.state = 'open' THEN ' (left: ' || NEW.next_step || ')' ELSE '' END, NEW.due_at, NEW.id);
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_work AFTER INSERT OR UPDATE ON work_items FOR EACH ROW EXECUTE FUNCTION ledger_work();

CREATE FUNCTION ledger_chase() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO ledger (at, kind, what, due_at, ref) SELECT NEW.sent_at, 'task_chased', goal, due_at, id FROM work_items WHERE id = NEW.item_id;
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_chase AFTER UPDATE OF sent_at ON work_messages FOR EACH ROW
  WHEN (NEW.kind = 'chase' AND NEW.sent_at IS NOT NULL AND OLD.sent_at IS NULL) EXECUTE FUNCTION ledger_chase();

CREATE FUNCTION ledger_watch() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.state = 'met' OR TG_OP = 'UPDATE' AND NEW.state = OLD.state THEN
    RETURN NULL;
  END IF;
  INSERT INTO ledger (kind, what, ref)
  VALUES (CASE NEW.state WHEN 'waiting' THEN 'watch_set' WHEN 'stopped' THEN 'watch_stopped' ELSE 'watch_expired' END,
    ledger_wait(NEW.kind, NEW.who, NEW.about, NEW.every), NEW.id);
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_watch AFTER INSERT OR UPDATE OF state ON waits FOR EACH ROW EXECUTE FUNCTION ledger_watch();

CREATE FUNCTION ledger_told() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO ledger (at, kind, what, ref) SELECT NEW.sent_at, 'watch_told', ledger_wait(kind, who, about, every), id FROM waits WHERE id = NEW.wait_id;
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_told AFTER UPDATE OF sent_at ON wait_news FOR EACH ROW
  WHEN (NEW.kind IN ('came', 'maybe') AND NEW.sent_at IS NOT NULL AND OLD.sent_at IS NULL) EXECUTE FUNCTION ledger_told();

CREATE FUNCTION ledger_untold() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO ledger (kind, what, ref) SELECT 'watch_untold', ledger_wait(kind, who, about, every), id FROM waits WHERE id = NEW.wait_id;
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_untold AFTER UPDATE OF skipped ON wait_news FOR EACH ROW
  WHEN (NEW.kind IN ('came', 'maybe') AND NEW.sent_at IS NULL AND OLD.skipped IS NULL AND NEW.skipped LIKE 'send%') EXECUTE FUNCTION ledger_untold();

CREATE FUNCTION ledger_alert() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  INSERT INTO ledger (at, kind, what, due_at, ref) VALUES (NEW.sent_at, 'alert_sent', NEW.note, NEW.due_at, NEW.id);
  RETURN NULL;
END
$$;
CREATE TRIGGER ledger_alert AFTER UPDATE OF sent_at ON alerts FOR EACH ROW
  WHEN (NEW.sent_at IS NOT NULL AND OLD.sent_at IS NULL) EXECUTE FUNCTION ledger_alert();

-- What is known of the time before. When a reminder was cancelled, or a task changed, was not kept.
INSERT INTO ledger (at, kind, what, due_at, outcome, result, action_id, ref)
SELECT * FROM (
  SELECT coalesce(decided_at, shown_at) AS at, kind, summary, NULL::timestamptz, ledger_outcome(state), coalesce(result, ''), id, NULL::bigint
    FROM pending_actions WHERE shown_at IS NOT NULL AND state NOT IN ('draft', 'pending')
  UNION ALL SELECT created_at, 'reminder_set', text || ledger_repeat(repeat, every), next_at, 'done', '', NULL, id FROM jobs
  UNION ALL SELECT r.sent_at, 'reminder_sent', j.text, NULL, 'done', '', NULL, j.id FROM job_runs r JOIN jobs j ON j.id = r.job_id WHERE r.sent_at IS NOT NULL
  UNION ALL SELECT created_at, CASE WHEN source_message_id IS NULL THEN 'task_added' ELSE 'task_taken' END, goal, due_at, 'done', '', NULL, id FROM work_items
  UNION ALL SELECT closed_at, CASE state WHEN 'done' THEN 'task_done' ELSE 'task_dropped' END, goal, due_at, 'done', '', NULL, id FROM work_items WHERE closed_at IS NOT NULL
  UNION ALL SELECT m.sent_at, 'task_chased', i.goal, i.due_at, 'done', '', NULL, i.id FROM work_messages m JOIN work_items i ON i.id = m.item_id WHERE m.kind = 'chase' AND m.sent_at IS NOT NULL
  UNION ALL SELECT created_at, 'watch_set', ledger_wait(kind, who, about, every), NULL, 'done', '', NULL, id FROM waits
  UNION ALL SELECT ended_at, CASE state WHEN 'stopped' THEN 'watch_stopped' ELSE 'watch_expired' END, ledger_wait(kind, who, about, every), NULL, 'done', '', NULL, id FROM waits WHERE ended_at IS NOT NULL AND state <> 'met'
  UNION ALL SELECT n.sent_at, 'watch_told', ledger_wait(w.kind, w.who, w.about, w.every), NULL, 'done', '', NULL, w.id FROM wait_news n JOIN waits w ON w.id = n.wait_id WHERE n.sent_at IS NOT NULL AND n.kind IN ('came', 'maybe')
  UNION ALL SELECT n.created_at, 'watch_untold', ledger_wait(w.kind, w.who, w.about, w.every), NULL, 'done', '', NULL, w.id FROM wait_news n JOIN waits w ON w.id = n.wait_id WHERE n.sent_at IS NULL AND n.skipped LIKE 'send%' AND n.kind IN ('came', 'maybe')
  UNION ALL SELECT sent_at, 'alert_sent', note, due_at, 'done', '', NULL, id FROM alerts WHERE sent_at IS NOT NULL
) before ORDER BY at;

-- A trigger runs its function whoever made the change; called outright, with a table of the caller's own, one would write any row.
REVOKE EXECUTE ON FUNCTION ledger_action(), ledger_job(), ledger_job_run(), ledger_work(), ledger_chase(), ledger_watch(), ledger_told(), ledger_untold(), ledger_alert() FROM PUBLIC;
GRANT SELECT ON ledger TO kaya_core;

-- migrate:down
DROP TRIGGER ledger_action ON pending_actions;
DROP TRIGGER ledger_job ON jobs;
DROP TRIGGER ledger_job_run ON job_runs;
DROP TRIGGER ledger_work ON work_items;
DROP TRIGGER ledger_chase ON work_messages;
DROP TRIGGER ledger_watch ON waits;
DROP TRIGGER ledger_told ON wait_news;
DROP TRIGGER ledger_untold ON wait_news;
DROP TRIGGER ledger_alert ON alerts;
DROP FUNCTION ledger_action(), ledger_job(), ledger_job_run(), ledger_work(), ledger_chase(), ledger_watch(), ledger_told(), ledger_untold(), ledger_alert(), ledger_outcome(text), ledger_wait(text, text, text, boolean), ledger_repeat(text, int);
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM ledger) THEN
    RAISE EXCEPTION 'ledger holds the record of what Kaya did; copy or empty it before rolling back';
  END IF;
END
$$;
DROP TABLE ledger;
