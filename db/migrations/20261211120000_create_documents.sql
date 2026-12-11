-- migrate:up
CREATE TABLE documents (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  source text NOT NULL CHECK (source IN ('chat', 'mail')),
  message_id bigint UNIQUE,
  mail_account text,
  mail_id text CHECK (mail_id ~ '^[0-9a-fA-F]{6,32}$'),
  part int CHECK (part >= 0),
  name text NOT NULL DEFAULT '' CHECK (char_length(name) <= 300),
  state text NOT NULL CHECK (state IN ('done', 'failed')),
  kind text CHECK (kind IN ('pdf', 'image', 'docx', 'text')),
  method text CHECK (method IN ('text_layer', 'ocr', 'docx', 'plain')),
  pages int CHECK (pages >= 0),
  pages_read int CHECK (pages_read >= 0),
  truncated boolean,
  text text NOT NULL DEFAULT '' CHECK (char_length(text) <= 100000),
  error text,
  created_at timestamptz NOT NULL DEFAULT now(),
  CHECK ((source = 'chat') = (message_id IS NOT NULL)),
  CHECK ((source = 'mail') = (mail_account IS NOT NULL AND mail_id IS NOT NULL AND part IS NOT NULL)),
  CHECK ((state = 'failed') = (error IS NOT NULL)),
  CHECK ((state = 'done') = (kind IS NOT NULL AND method IS NOT NULL AND pages IS NOT NULL AND pages_read IS NOT NULL AND truncated IS NOT NULL)),
  UNIQUE (mail_account, mail_id, part)
);

COMMENT ON TABLE documents IS 'The text in a file DJ received or sent: a document or photo in a chat, or a mail attachment he asked about. Read by the extract service, on this machine. A file with no text, such as a photo of a view, is done with empty text.';
COMMENT ON COLUMN documents.message_id IS 'messages.id of a chat file. Not a foreign key: the chat tables belong to the gateway, and a deleted message hides its document.';
COMMENT ON COLUMN documents.part IS 'Which attachment of the mail, counted from 0 in the order the mail lists them: two can share a name.';
COMMENT ON COLUMN documents.name IS 'The file name the sender gave, for showing only. Never used as a path.';
COMMENT ON COLUMN documents.error IS 'Why there is no text (a short code), such as the file never arriving or being locked';

CREATE INDEX documents_message_idx ON documents (message_id) WHERE message_id IS NOT NULL;

CREATE TABLE document_chunks (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  document_id bigint NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
  seq int NOT NULL CHECK (seq >= 0),
  text text NOT NULL CHECK (char_length(text) BETWEEN 1 AND 4000),
  model text NOT NULL,
  embedding halfvec(1024),
  skipped text,
  CHECK ((embedding IS NULL) = (skipped IS NOT NULL)),
  UNIQUE (document_id, seq)
);

COMMENT ON TABLE document_chunks IS 'A document''s text in pieces of a few paragraphs, each embedded once, so a document can be found by what it is about and only its relevant pieces read';
COMMENT ON COLUMN document_chunks.skipped IS 'Why the embedding service would not take this piece (a short code); it is still found by its words';

CREATE INDEX document_chunks_embedding_idx ON document_chunks USING hnsw (embedding halfvec_cosine_ops);
CREATE INDEX document_chunks_words_idx ON document_chunks USING gin (to_tsvector('simple', text));

CREATE TABLE document_reading (
  id smallint PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  started_after bigint NOT NULL
);

COMMENT ON TABLE document_reading IS 'Where reading photos started: only photos stored after it are read, never those already in the history. Documents go back DOCUMENTS_HISTORY_DAYS.';

INSERT INTO document_reading (started_after) SELECT coalesce(max(id), 0) FROM messages;

CREATE INDEX messages_files_idx ON messages (sent_at DESC, id) WHERE kind IN ('document', 'image') AND deleted_at IS NULL;

GRANT SELECT, INSERT, DELETE ON documents, document_chunks TO kaya_core;
GRANT SELECT ON document_reading TO kaya_core;
GRANT SELECT (message_id) ON media_requests TO kaya_core;

-- migrate:down
REVOKE SELECT (message_id) ON media_requests FROM kaya_core;
DROP INDEX messages_files_idx;
DROP TABLE document_reading;
DROP TABLE document_chunks;
DROP TABLE documents;
