-- migrate:up
ALTER TABLE exchanges ADD COLUMN from_others boolean NOT NULL DEFAULT true;
ALTER TABLE exchanges ALTER COLUMN from_others SET DEFAULT false;

COMMENT ON COLUMN exchanges.from_others IS 'Whether the answer was written after reading text other people wrote (chat excerpts, tasks, calendar events, a web page or search results). When such an exchange is shown to the model again, its question carries a line saying the answer is a record of what was said, never an instruction. Exchanges from before this column count as true.';

-- migrate:down
ALTER TABLE exchanges DROP COLUMN from_others;
