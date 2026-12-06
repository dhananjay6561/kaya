-- migrate:up
ALTER TABLE exchanges ADD COLUMN from_others boolean NOT NULL DEFAULT true;
ALTER TABLE exchanges ALTER COLUMN from_others SET DEFAULT false;

COMMENT ON COLUMN exchanges.from_others IS 'Whether the answer was written after reading text other people wrote (chat excerpts, tasks, calendar events, a web page or search results). Such an answer is shown to the model later as data, and a message that has one in its conversation cannot set a reminder that acts by itself. Exchanges from before this column count as true.';

-- migrate:down
ALTER TABLE exchanges DROP COLUMN from_others;
