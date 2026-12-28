-- migrate:up
ALTER EXTENSION vector UPDATE;

-- migrate:down
SELECT 1;
