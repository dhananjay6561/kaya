-- migrate:up
CREATE TABLE google_accounts (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  subject text NOT NULL UNIQUE CHECK (subject ~ '^[[:graph:]]{1,255}$'),
  email text NOT NULL CHECK (email = lower(btrim(email)) AND email ~ '^[^@[:space:]]+@[^@[:space:]]+$' AND char_length(email) <= 320),
  refresh_token bytea NOT NULL CHECK (octet_length(refresh_token) BETWEEN 29 AND 8192),
  scopes text[] NOT NULL CHECK (cardinality(scopes) BETWEEN 1 AND 50 AND array_position(scopes, NULL) IS NULL),
  connected_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  broken_at timestamptz
);

CREATE UNIQUE INDEX google_accounts_email_idx ON google_accounts (email);

COMMENT ON TABLE google_accounts IS 'Google accounts DJ connected to Kaya, one row each, picked by him on Google''s own screen; kept until he disconnects one';
COMMENT ON COLUMN google_accounts.subject IS 'Google''s own id for the account, which stays the same when its address changes';
COMMENT ON COLUMN google_accounts.email IS 'The account''s address as Google reported it, lower case';
COMMENT ON COLUMN google_accounts.refresh_token IS 'The refresh token, sealed with AES-256-GCM under GOOGLE_TOKEN_KEY: a nonce, then the ciphertext. Access tokens are never stored.';
COMMENT ON COLUMN google_accounts.scopes IS 'What Google granted at the last connect';
COMMENT ON COLUMN google_accounts.broken_at IS 'When Google refused the refresh token (revoked or expired); the account must be connected again';

CREATE TABLE google_links (
  state text PRIMARY KEY CHECK (state ~ '^[A-Za-z0-9_-]{32,128}$'),
  verifier text NOT NULL CHECK (verifier ~ '^[A-Za-z0-9._~-]{43,128}$'),
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  used_at timestamptz,
  email text,
  CHECK (expires_at > created_at AND expires_at <= created_at + interval '1 hour'),
  CHECK (email IS NULL OR used_at IS NOT NULL)
);

COMMENT ON TABLE google_links IS 'Links Kaya gave DJ to connect a Google account, each good once until it expires; old ones are deleted when a new one is made';
COMMENT ON COLUMN google_links.state IS 'The random state in the link, which Google hands back with the code';
COMMENT ON COLUMN google_links.email IS 'The account the link connected, once it did, so opening the same callback again says so instead of failing';
COMMENT ON COLUMN google_links.verifier IS 'The PKCE verifier for the link, sent with the code when it is exchanged';

GRANT SELECT, INSERT, UPDATE, DELETE ON google_accounts, google_links TO kaya_core;

-- migrate:down
DROP TABLE google_links;
DROP TABLE google_accounts;
