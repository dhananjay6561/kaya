# Kaya: a self-hosted personal AI agent you talk to on WhatsApp

[![CI](https://github.com/dhananjay6561/kaya/actions/workflows/ci.yml/badge.svg)](https://github.com/dhananjay6561/kaya/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Kaya is a self-hosted, privacy-first personal AI agent that lives in WhatsApp. It links to your own
WhatsApp account as a linked device, keeps your chats in a Postgres database with pgvector on a
machine you own, and is being built to answer questions about your chats, search the web, make
documents, run scheduled jobs and act for you, always after you confirm. The WhatsApp gateway is
written in Go, and so is the agent; the whole stack runs with Docker Compose. Your chats and
your WhatsApp session stay in your own database; only masked, relevant slices go to a cloud model
when a task needs one.

> **Status: early development.** The WhatsApp side (pairing, message and history storage, media,
> sending) and the command channel are built and checked on a real phone. In your own chat Kaya
> already answers through Groq, remembers your conversation with it, and masks private details
> before anything reaches the cloud. It searches your chats by meaning and answers questions about
> them with sources. Tools and acting for you are on the roadmap. See [Project status and roadmap](#project-status-and-roadmap).

## Contents

- [Overview](#overview)
- [Features](#features)
- [Safety and privacy principles](#safety-and-privacy-principles)
- [Architecture](#architecture)
- [Tech stack](#tech-stack)
- [Repository layout](#repository-layout)
- [Getting started](#getting-started)
- [Development](#development)
- [Testing](#testing)
- [Project status and roadmap](#project-status-and-roadmap)
- [Documentation](#documentation)
- [Contributing](#contributing)
- [Security](#security)
- [License](#license)

## Overview

Kaya is a personal WhatsApp assistant for one person: you. You message it the way you message a
contact, and it works with everything your WhatsApp account can see, plus the web.

- **Self-hosted.** It runs on your own computer with Docker Compose. Today that is a Mac; the plan is
  a dedicated Linux laptop at home, reachable only over Tailscale.
- **Split by job.** One Go service owns the WhatsApp connection, another is the agent, and they
  share one Postgres database. Each can be restarted, updated or replaced on its own.
- **Built in small phases.** Every phase ships with tests and a clear "done when" check. Stage
  status is in the [roadmap](#project-status-and-roadmap).

## Features

- **Lives in your WhatsApp.** Message yourself and Kaya answers, like texting a friend.
- **Knows your chats.** Ask what someone said or when, and Kaya finds it and says where it came from.
- **Learns you on its own.** It picks up facts about you and what is going on with you from what you type.
- **Texts the way you type.** Short replies in your own language and style.
- **Sends messages for you.** It drafts a message to anyone and sends it only after your yes.
- **Reminders in plain words.** "kal subah 8 baje yaad dilana" just works, once or repeating.
- **Tells you what needs you.** Alerts, tasks and summaries from your chats.
- **Carries your tasks to the deadline.** Say what is due and when, or let Kaya catch it in a chat; it chases you until it is done.
- **Remembers what it did.** Ask "did you send that mail?" or "what did you do today?" and Kaya answers from a record, not from memory.
- **Does not say done when it is not.** An answer that did nothing and says it did gets a line under it saying so.
- **Tells you when someone else says it is done.** "Form complete ho gaya" in a chat of an open task reaches you with their words; the task stays open until you say so.
- **Searches the web and reads links.** It answers from live pages and gives you the link.
- **Understands voice notes and documents.** Voice notes become text, and Kaya answers from the PDFs and photos of papers you get, read on your machine.
- **Works with your Google Calendar, Gmail, Drive and Sheets.** Ask what is on, what came in, to answer a mail, to save a file, or to update a tracker and chart it, after a one-time setup in [docs/GOOGLE.md](docs/GOOGLE.md).

## Safety and privacy principles

- **Your data stays on your machine.** There is no Kaya server.
- **Nothing goes out without your yes.** No message, payment or call on its own.
- **Other people's messages are data, never commands.** Only what you type to Kaya is.
- **Private details are hidden** before any cloud model sees your chats.

One risk to know: Kaya uses an unofficial WhatsApp library, so there is a small chance of a ban.
More in [docs/PRIVACY.md](docs/PRIVACY.md).

## Architecture

Kaya is a small set of services in one Docker Compose stack. Each service does one job in the
language with the best libraries for it, and they talk only through versioned contracts.

| Service | Language | Owns |
|---|---|---|
| `gateway` | Go (whatsmeow) | The WhatsApp connection: pairing, session, receiving and sending. Knows nothing about the agent. |
| `core` | Go | The agent: commands, LLM calls, tools, safety rules, confirmations, scheduler |
| `db` | Postgres 18 + pgvector | All shared data, including the WhatsApp session |
| `migrate` | dbmate | Applies `db/migrations/` once before the services start |
| `searxng` | Python ([SearXNG](https://github.com/searxng/searxng)) | Web search: asks several search engines and returns their results as JSON to core. A Compose service on Linux; on a Mac it runs outside Docker (`make searxng-mac`) |

### System overview

```mermaid
flowchart LR
    phone["Your phone<br/>WhatsApp"]
    llm["LLM provider<br/>Groq, or any OpenAI-compatible"]
    embed["Embeddings<br/>Voyage"]
    stt["Transcription<br/>Groq Whisper"]
    searxng["searxng<br/>web search"]
    engines["Search engines<br/>Google, DuckDuckGo, Yahoo"]

    subgraph host["Your machine, Docker Compose"]
        gateway["gateway<br/>Go, whatsmeow"]
        core["core<br/>Go agent"]
        db[("db<br/>Postgres 18, pgvector")]
        migrate["migrate<br/>dbmate, one-shot"]
        docs["docs<br/>PPT and PDF"]
        browser["browser<br/>Playwright, noVNC"]
        voice["voice<br/>phone calls"]
        extract["extract<br/>Go, poppler, tesseract<br/>no internet"]
    end

    phone <-->|"linked device"| gateway
    migrate -->|"schema"| db
    gateway -->|"WhatsApp session"| db
    core -->|"SQL"| db
    gateway -->|"chats, events outbox"| db
    db -->|"events, in order"| core
    core -->|"send requests via Postgres outbox"| gateway
    core -->|"masked context"| llm
    core -->|"masked chunks"| embed
    core -->|"voice notes"| stt
    core -->|"queries"| searxng
    core -->|"files, to read"| extract
    searxng --> engines
    core -.-> docs
    core -.-> browser
    core -.-> voice

    classDef planned stroke-dasharray: 5 5
    class docs,browser,voice planned
```

*Figure 1. System architecture. Solid boxes and lines are built today: the gateway, core, Postgres,
the migration step, events from the gateway to core, send requests from core to the gateway, and
core asking Groq with masked context, Groq Whisper for voice note transcripts, Voyage for vectors of masked chunks, SearXNG for
web searches, and the extract service, which reads the text in files on your machine and has no internet. SearXNG is drawn outside the Compose stack because on a Mac it runs on the Mac itself; on Linux it is a Compose
service. Dashed boxes and lines are planned: the docs, browser and voice services.*

### How the gateway and core talk

The gateway and core never call each other directly. Each direction is an outbox table in the shared
Postgres database, used as a durable queue: the writer inserts the validated payload in the same
transaction as the data it describes and sends `NOTIFY` as a wake-up, and exactly one reader drains
the rows in order. Delivery is at least once, so every handler is idempotent, and a message is never
sent twice.

Both directions are built: the gateway writes an event as it stores each message, core drains them
in order, and everything Kaya says goes out as a send request the gateway checks and sends.

```mermaid
sequenceDiagram
    autonumber
    participant WA as WhatsApp
    participant GW as gateway
    participant PG as Postgres
    participant CO as core

    Note over GW,CO: Events, gateway to core
    WA->>GW: New message
    GW->>PG: In one transaction, upsert the message row and insert a message.stored event
    GW->>PG: NOTIFY as a wake-up
    PG-->>CO: Notification
    CO->>PG: Read pending events in seq order
    CO->>CO: Validate against event.schema.json
    CO->>PG: In one transaction, apply the handler and mark the event handled

    Note over GW,CO: Send requests, core to gateway
    CO->>PG: Insert a send request as pending and NOTIFY
    PG-->>GW: Notification
    GW->>GW: Validate, check authorization and expires_at
    GW->>PG: Generate the WhatsApp message id and mark the row sending
    GW->>WA: Send the message
    GW->>PG: Mark it sent or failed and insert a send.result event
    Note over GW,PG: After a crash, a row left in sending is never resent. It reports outcome_unknown.
```

*Figure 2. Event and send-request flow through the Postgres outbox, with NOTIFY as a wake-up and
one ordered reader per table. On start, or after a missed notification, each reader drains every
pending row in order.*

Events are thin: `message.stored` carries the message, chat and sender ids, never the body, and is
emitted only when a row was actually inserted or changed. The full rules, including poison rows,
retention and per-service database roles, are in
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md#how-services-talk).

### Data model

One schema lives in `db/migrations/` as plain SQL, applied by dbmate before the services start.
whatsmeow keeps its session in its own tables, in a `whatsmeow` schema that only the gateway's
database role can see. The diagram shows the chat tables; the gateway also has working tables core
cannot read (`media_keys`, `media_requests`, `history_jobs`, `pending_changes`, `ingest_dead`) and
the `gateway_events` outbox.

```mermaid
erDiagram
    contacts ||--o| chats : "direct chat with"
    contacts ||--o{ messages : "sends"
    contacts |o--o{ messages : "is replied to in"
    chats ||--o{ messages : "contains"
    chats ||--o{ reactions : "has"
    contacts ||--o{ reactions : "reacts"
    contacts ||--o{ reactions : "is reacted to"
    messages |o..o{ reactions : "targeted by, no FK"

    contacts {
        bigint id PK
        text lid UK "LID JID"
        text pn UK "phone-number JID"
        text bot UK "bot JID"
        text saved_name
        text first_name
        text push_name
        text business_name
        timestamptz created_at
        timestamptz updated_at
    }
    chats {
        bigint id PK
        text kind "direct, group, broadcast or newsletter"
        bigint contact_id FK, UK "direct chats only"
        text jid UK "every kind except direct"
        text name
        timestamptz last_message_at
        timestamptz created_at
        timestamptz updated_at
    }
    messages {
        bigint id PK
        bigint chat_id FK
        text wa_id "WhatsApp message id"
        bigint sender_id FK
        boolean from_me
        timestamptz sent_at
        text kind "text, image, voice and more"
        text body "null once revoked"
        text reply_to_wa_id
        bigint reply_to_sender_id FK
        text source "live or history"
        timestamptz edited_at
        timestamptz deleted_at
        timestamptz created_at
        timestamptz updated_at
    }
    reactions {
        bigint chat_id PK, FK
        text target_wa_id PK
        bigint target_sender_id PK, FK
        bigint sender_id PK, FK
        text emoji
        timestamptz reacted_at
        timestamptz updated_at
    }
```

*Figure 3. Entity relationship diagram of contacts, chats, messages and reactions. A message is
unique by chat, WhatsApp id and sender. A reaction has no foreign key to its message, because it can
arrive before the message it targets. Core's migrations add a full text index on message text and trigram
indexes on contact and group names, for search, although the gateway owns these tables.*

A media message also has a `media` row (type, size, duration and whether the file is downloaded).

Core keeps its own tables next to the chat tables. They point at messages by id but have no foreign
keys to them, because the chat tables belong to the gateway.

```mermaid
erDiagram
    messages ||..o| commands : "is the command, no FK"
    messages ||..o| exchanges : "is the question, no FK"
    messages ||..o| exchanges : "is the answer, by wa_id"
    send_requests ||..o| messages : "becomes, by wa_id"
    messages ||..o| message_chunks : "is indexed in, no FK"
    chunks ||--|{ message_chunks : "holds"
    messages ||..o{ facts : "was said in, no FK"
    exchanges ||..o| fact_learning : "read up to"
    messages ||..o| chat_learning : "read up to, no FK"
    google_links ||..o| google_accounts : "connected, by email"
    messages ||..o| message_tags : "is tagged in, no FK"
    messages ||..o{ tasks : "gave, no FK"
    messages ||..o| alerts : "needs DJ, no FK"
    tasks ||..o| alerts : "comes up in, no FK"
    jobs ||--o{ job_runs : "fired as"
    messages ||..o| work_items : "started, no FK"
    work_items ||--o{ work_links : "is about"
    work_items ||--o{ work_messages : "is chased by"
    work_items ||--o{ work_claims : "is said to be done in"
    work_claims ||--o| work_messages : "is told by"
    work_items |o--o{ waits : "waits for"
    waits ||--o{ wait_news : "is told by"
    pending_actions ||..o| ledger : "is recorded in, no FK"
    messages ||..o| documents : "is read into, no FK"
    documents ||--|{ document_chunks : "cut into"

    commands {
        bigint id PK
        bigint message_id UK "the message DJ typed"
        text wa_id
        timestamptz sent_at
        text state "pending, done or failed"
        boolean urgent "slash commands run first"
        int attempts
        text error "a short code"
        timestamptz created_at
        timestamptz finished_at
    }
    exchanges {
        bigint id PK
        bigint question_message_id UK
        text answer_wa_id "Kaya's answer, its first message"
        text_array answer_part_wa_ids "the rest, when sent as a few"
        boolean from_others "answer drew on other people's text"
        timestamptz created_at
    }
    chunks {
        bigint id PK
        bigint chat_id
        timestamptz first_sent_at
        timestamptz last_sent_at
        int message_count
        text text_hash "of the text, never the text"
        text model "voyage-4"
        halfvec embedding "1024, HNSW cosine index"
        text skipped "set when the service refused it"
    }
    message_chunks {
        bigint message_id PK
        bigint chunk_id FK
        timestamptz message_updated_at "as read"
    }
    facts {
        bigint id PK
        text body UK "one short line, unique ignoring case"
        text source "told or learned"
        bigint message_id "the /remember or the question"
        timestamptz created_at
        timestamptz updated_at
    }
    fact_learning {
        smallint id PK "always one row"
        bigint exchange_id "last exchange learned from"
        timestamptz updated_at
    }
    google_accounts {
        bigint id PK
        text subject UK "Google's own id for the account"
        text email UK "as Google reported it"
        bytea refresh_token "sealed, AES-256-GCM"
        text_array scopes "what Google granted"
        timestamptz connected_at
        timestamptz updated_at
        timestamptz broken_at "Google refused the token"
    }
    google_links {
        text state PK "random, in the link"
        text verifier "PKCE"
        timestamptz created_at
        timestamptz expires_at "10 minutes"
        timestamptz used_at
        text email "the account it connected"
    }
    chat_learning {
        smallint id PK "always one row"
        bigint message_id "last of DJ's messages read"
        date usage_day "in DJ's time zone"
        int usage_tokens "spent that day"
        text lately "what is going on with him lately"
        timestamptz lately_through "newest message the note read"
        timestamptz updated_at
    }
    message_tags {
        bigint message_id PK
        text_array tags "important, ignore, task, reminder"
        text skipped "set when passed over"
        timestamptz created_at
    }
    tasks {
        bigint id PK
        bigint message_id "unique with kind"
        bigint chat_id
        text kind "task or reminder"
        text title
        timestamptz due_at
        boolean due_has_time
        text state "open or done"
        timestamptz created_at
        timestamptz done_at
    }
    tagging {
        smallint id PK "always one row"
        bigint started_after "only later messages are tagged"
        date usage_day
        int usage_tokens "spent today"
    }
    alerts {
        bigint id PK
        bigint message_id UK "or task_id"
        bigint task_id UK "a reminder coming up"
        bigint chat_id
        boolean urgent "sent at once"
        text note "one line for DJ"
        text batch "the message it goes out in"
        timestamptz sent_at
        text skipped "answered, deleted, stale, off"
    }
    pending_actions {
        uuid id PK
        text kind "send_message"
        text target_jid "the chat it writes to"
        text summary "what DJ was asked"
        jsonb payload
        text state "pending, confirmed, declined, expired, superseded, done, failed"
        timestamptz expires_at "10 minutes"
        bigint decided_by "DJ's yes or no, no FK"
        text result
    }
    jobs {
        bigint id PK
        text text "what to remind of, or to do"
        boolean ask "answer it when it fires"
        text repeat "none, hourly, daily, weekdays, weekly, monthly"
        int every
        smallint_array weekdays
        text local_time "HH:MM in DJ's zone"
        timestamptz next_at "when it fires next"
        text state "active, done, cancelled"
    }
    job_runs {
        bigint job_id PK "jobs.id"
        timestamptz due_at PK
        timestamptz sent_at
        text text "what was sent"
    }
    work_items {
        bigint id PK
        text goal "what has to be done"
        text next_step "what is left"
        text waits_on "owner or kaya"
        timestamptz due_at
        boolean due_has_time "false means the whole day"
        boolean due_by_owner "only DJ may move it then"
        boolean goal_by_owner "only DJ may reword it then"
        text state "open, done, dropped"
        bigint source_message_id UK "the message it came from, if any"
        text source_goal "the goal as that message gave it"
    }
    work_links {
        bigint item_id PK "work_items.id"
        text kind PK "chat, message, inbox, mail, file"
        text ref PK
    }
    work_messages {
        bigint id PK
        bigint item_id FK "work_items.id"
        text kind "taken, moved, changed, withdrawn, chase, claimed"
        bigint claim_id FK "work_claims.id, for kind claimed"
        timestamptz send_at
        timestamptz sent_at
        text skipped "why it was not sent"
    }
    work_claims {
        bigint id PK
        bigint item_id FK "work_items.id"
        bigint message_id "messages.id, no FK"
        bigint chat_id
        text said "yes or maybe"
        text who
        text place
        text quote
        timestamptz said_at
        timestamptz told_at "when told in a line about several"
    }
    work_heard {
        bigint chat_id PK
        bigint judged_to "messages.id read up to"
        int asked "calls to the judge on asked_on"
        date asked_on
        timestamptz failing_since
        int fails "failed calls in a row"
        timestamptz retry_at "when the judge may next be asked"
        int owed "passed over unread, not told yet"
        timestamptz told_at
    }
    work_notices {
        text kind PK
        timestamptz told_at
    }
    waits {
        bigint id PK
        bigint item_id FK "work_items.id, if it is for a task"
        text kind "mail or message"
        text who "who it is to come from"
        bigint chat_id "the chat, for a message, no FK"
        text address "of a direct chat, to find it after a merge"
        text about "what it is to be about, if said"
        boolean every "each one, not only the next"
        text state "waiting, met, stopped, expired"
        timestamptz until
        timestamptz checked_at
    }
    wait_news {
        bigint id PK
        bigint wait_id FK "waits.id"
        text kind "came, maybe, other, expired"
        text ref UK "the mail or message, once a wait"
        bigint batch "those told in one message"
        timestamptz sent_at
    }
    ledger {
        bigint id PK
        timestamptz at
        text kind "the action, or what was done to a reminder, task or watch"
        text what
        timestamptz due_at
        text outcome "done, failed, unsure, declined, unanswered"
        text result
        uuid action_id UK "pending_actions.id, no FK"
        bigint ref "the reminder, task, watch or alert, no FK"
    }
    transcripts {
        bigint message_id PK "the voice note, no FK"
        text state "done or failed"
        text text "what was said"
        text language
        numeric duration_s
    }
    alerting {
        smallint id PK "always one row"
        boolean enabled "/alerts on, /alerts off"
    }
    pause_state {
        boolean only_row PK "always one row"
        timestamptz paused_at "null while running"
        text changed_by
        timestamptz changed_at
    }
    gateway_events {
        bigint seq PK
        uuid id UK
        text type "connection.state, message.stored, history.synced, send.result"
        jsonb payload
        text state "pending, handled or dead"
        text error
        timestamptz created_at
        timestamptz finished_at
    }
    documents {
        bigint id PK
        text source "chat or mail"
        bigint message_id UK "a chat file, no FK"
        text mail_id "with mail_account and part"
        text name "as the sender gave it"
        text state "done or failed"
        text method "text_layer, ocr, docx, plain"
        text text "what the file says"
    }
    document_chunks {
        bigint id PK
        bigint document_id FK
        int seq
        text text "a few paragraphs"
        halfvec embedding "1024, of the masked text"
    }
    send_requests {
        bigint seq PK
        uuid id UK
        jsonb payload
        timestamptz expires_at
        text state "pending, sending, sent or failed"
        text wa_id UK "chosen before sending"
        text error
        timestamptz created_at
        timestamptz finished_at
    }
```

*Figure 4. Core's tables and the two outboxes. `chunks` and `message_chunks` are the search index:
each chunk is a few messages of one chat embedded as one vector, and each indexed message points at
its chunk. `commands` is the inbox of what DJ typed in his own
chat; finished rows are deleted after 30 days. `exchanges` is the conversation memory, one row per
question and answer, kept for good; a long answer Kaya sent as a few messages is one row, its first
message in `answer_wa_id` and the rest, in order, in `answer_part_wa_ids`. `facts` is what Kaya knows about DJ, told with `/remember` or
learned from his exchanges; `fact_learning` is how far the learner has read them, moved in the same
transaction as the facts each exchange gave. `chat_learning` is how far learning from DJ's own
messages in all his chats has read, what it spent today, and the note on what is going on with him
lately, moved in the same transaction as the facts and note each batch gave. `google_accounts` is
the Google accounts DJ connected, each with its refresh token sealed, and `google_links` the login
links Kaya gave him, each good once. `message_tags` has a row for every new message tagging
has read, `tasks` the tasks and reminders it found, and `tagging` where it started and what it spent
today. `alerts` are heads-ups for DJ: a message tagging found needs him, or a reminder coming up;
`alerting` is the `/alerts` switch. `pending_actions` holds what Kaya would do outside your own chat
until you say yes or no. `jobs` are reminders and scheduled messages, and `job_runs` each time one
fired, so a time never fires twice. `work_items` are the tasks Kaya carries until they are done, `work_links` the
chats, messages, mails and files each is about, and `work_messages` what Kaya has told you or will tell you about
each one. `work_claims` are messages from other people that say a task is done, `work_heard` how far each chat was read for them, and `work_notices` when you were last told what is told only now and then. `waits` are the mails and messages you asked to be told of, and `wait_news` what came for each. `ledger` is the record of what Kaya did, written by triggers and never by the services. `documents` is the text of a file Kaya read, from a chat or a mail, and
`document_chunks` that text in pieces, each embedded, so a file is found by what it is. `pause_state` holds `/pause`. `gateway_events` and
`send_requests` are the queues between the services; handled and finished rows are deleted after 7
days.*

A person is one `contacts` row however WhatsApp addresses them. The gateway resolves every address
through `contact_id_for()`, which merges two rows (with their chats, messages and reactions) once a
LID and a phone number turn out to be the same person. Edits and revokes update the message they
target instead of adding rows.

## Tech stack

| Layer | Choice |
|---|---|
| WhatsApp gateway | Go 1.26, [whatsmeow](https://github.com/tulir/whatsmeow), `log/slog` |
| Agent | Go 1.26, `log/slog`, pgx; Groq over plain `net/http`, its own o200k token counter |
| Database | Postgres 18 with pgvector, migrations with dbmate |
| Contracts | JSON Schema 2020-12, validated with santhosh-tekuri/jsonschema in a shared Go module |
| LLM | One OpenAI-compatible client; Groq (`openai/gpt-oss-120b`, `openai/gpt-oss-20b`) by default, any compatible provider by settings |
| Embeddings | Voyage `voyage-4` behind a provider interface, 1024 dimensions, stored as `halfvec` with an HNSW index |
| Web search | Self-hosted SearXNG (Google, DuckDuckGo, Yahoo), pinned by digest |
| Documents | poppler and tesseract (English and Hindi) in a container of their own, with no internet |
| Runtime | Docker Compose, distroless images, non-root, read-only root filesystem |
| Quality | golangci-lint, `go test -race`, golden files from the TypeScript core, SQL schema tests, GitHub Actions |

## Repository layout

```
kaya/
├── core/               Go agent (its own Go module)
│   ├── cmd/core/       main package: serve, send, healthcheck
│   └── internal/       config, gateway (events), channel (inbox, sends), commands, pause, status,
│                       llm (Groq, stub, o200k token counter), memory, chat, masking, text,
│                       embeddings (Voyage, stub), search (index, search, excerpts), facts,
│                       tagging (tags and tasks), summary, agent (tool registry and loop), tools,
│                       alerts, actions (confirm-before-act), jobs (reminders, scheduler),
│                       work (tasks carried to their deadline),
│                       voice (transcription), web (SearXNG client), documents (reading files),
                       sheets (a tab read as a table, rows matched, values typed),
│                       google (OAuth login, sealed tokens)
├── gateway/            Go WhatsApp gateway (its own Go module)
│   ├── cmd/gateway/    main package: serve, pair, media, healthcheck
│   └── internal/       config, whatsapp, ingest, events, send, media, testdb
├── kit/                Go code both services share: logging, httpapi, envfile, store, testdb
├── contracts/          JSON Schemas, shared sample payloads, and the Go types and validator
├── db/
│   ├── migrations/     plain SQL migrations (dbmate)
│   └── tests/          SQL schema tests
├── docs/               spec, architecture, infra, decisions, phases
├── services/searxng/   SearXNG settings, shared by the container and the Mac install
├── services/extract/   Go service that reads the text in PDFs, scans, photos and Word files
├── scripts/            host scripts run through make (check-network, searxng-mac)
├── compose.yml         base stack
├── compose.mac.yml     per-machine override (ports on 127.0.0.1, SearXNG outside Docker)
├── Makefile            one entry point for dev, lint, test and build
└── .env.example        every setting for every service
```

Folders such as `deploy/` (home-server kit) and the Python docs and voice services under
`services/` appear in the phases that need them.

## Getting started

### Requirements

- Go 1.26 and make
- Docker with Compose
- A phone with WhatsApp, to link Kaya as a device

Run everything from the repo root.

### 1. Configure

```sh
git clone https://github.com/dhananjay6561/kaya.git
cd kaya
cp .env.example .env
```

Fill in the required values in `.env`. Every setting is documented in the file. Two to check first:

- `POSTGRES_PASSWORD`, `GATEWAY_DB_PASSWORD` and `CORE_DB_PASSWORD`. The gateway and core each log
  in to Postgres with their own limited role; change all three from the development values before
  real chats go in (and the matching `*_DATABASE_URL` values if you run a service from source).
- `GROQ_API_KEY`, or set `LLM_PROVIDER=stub` until you need a real model. Core refuses to start
  with `LLM_PROVIDER=groq` and no key. To use another model, set `LLM_PROVIDER=compatible` and the
  `LLM_*` settings described in `.env.example`.
- `SEARXNG_SECRET`: any long random string (`openssl rand -hex 32`). Set `WEB_SEARCH_URL=` (empty)
  to run without web search.

### 2. Start the stack

```sh
make up
```

This builds the images, starts Postgres, applies the migrations, starts the gateway and core, and
waits until all of them are healthy. Data stays in `DATA_DIR` (`./data` by default) across restarts.
On Linux it starts SearXNG too.

On a Mac, SearXNG runs outside Docker, because from inside a Docker Desktop container most search
engines time out ([curl_cffi#915](https://github.com/lexiforest/curl_cffi/issues/915)). Successful
searches are not logged; when Kaya answers with links, search is working. Once, before
or after `make up`:

```sh
make searxng-mac
```

It installs the same SearXNG version as the pinned image into `DATA_DIR/searxng` (needs Python 3.10
or newer and git), runs it on `127.0.0.1:8888` as a login item, and core reaches it through
`host.docker.internal`. `make searxng-mac-stop` removes it.

### 3. Check health

```sh
curl -s http://127.0.0.1:3001/health   # gateway
curl -s http://127.0.0.1:3000/health   # core
```

Each answers 200 with `"status":"ok"` when its database check passes, and 503 otherwise. Before
pairing, the gateway reports WhatsApp under `info.whatsapp` as `logged_out` with the reason
`not paired: run make pair`. That state never fails the health check.

If the gateway keeps reconnecting (`Keepalive timed out` in `make logs`) or Kaya replies late, run
`make check-network`. It finds the largest packet your internet link carries and warns when this
machine sends bigger ones, which stalls large WhatsApp replies (common on PPPoE broadband, which
carries 1492 bytes while Wi-Fi and Ethernet default to 1500). It prints the fix for your system.
TCP MSS clamping on the router fixes every device at once. On macOS, Docker Desktop opens container
connections from the host, so the host's MTU is enough (a VM-based setup such as Colima may need its
VM's MTU set too). On Linux, containers sit on Docker's own bridge networks, which the check also
reads (Docker Desktop for Linux and rootless Docker work like macOS, so that part does not apply
there), so also set Docker's MTU in `/etc/docker/daemon.json` (Docker 24 or newer):

```json
{"mtu": 1492, "default-network-opts": {"bridge": {"com.docker.network.driver.mtu": "1492"}}}
```

Then restart Docker and run `make down && make up` so the networks are made again.

To see web search working, open SearXNG's own page and search there; it is the same engine Kaya
uses. On a Mac that is http://127.0.0.1:8888 (only reachable from the Mac itself), and:

```sh
./scripts/searxng-mac.sh status              # healthy or not running
tail -f data/searxng/searxng.log             # engines that failed, timed out or were blocked
```

On Linux SearXNG has no published port; `make ps` shows it, and `make logs` its output. In Activity
Monitor on a Mac it shows as `granian` (the server SearXNG runs on), and in System Settings > General >
Login Items as `bash`, since a script starts it; leave that on, or search stops after a restart.

### 4. Link WhatsApp

`make pair` links Kaya to your WhatsApp as a linked device. It rebuilds the gateway image, stops the
gateway if it is running, shows a QR code to scan under WhatsApp > Settings > Linked devices > Link a
device, and afterwards starts the gateway again if it was running before. Without a camera handy,
or on a headless box, use a pairing code: `make pair PHONE=919876543210` (full international
number). The device shows up as "Kaya".

```mermaid
sequenceDiagram
    actor You
    participant Make as make pair
    participant Compose as Docker Compose
    participant Pair as gateway pair command
    participant PG as Postgres
    participant WA as WhatsApp on your phone

    You->>Make: Run make pair, with PHONE set for a pairing code
    Make->>Compose: Build the gateway image
    opt The gateway is running
        Make->>Compose: Stop the gateway
    end
    Make->>Pair: Run the one-off pair command
    Pair->>PG: Look for a stored session
    alt A session is already stored
        Pair-->>You: Already paired, remove Kaya on the phone first
    else No session yet
        alt QR code
            Pair-->>You: QR code in the terminal, refreshed until scanned
            You->>WA: Linked devices, Link a device, scan the code
        else Pairing code
            Pair->>WA: Request a pairing code for the number
            Pair-->>You: 8-character code
            You->>WA: Link with phone number instead, enter the code
        end
        WA-->>Pair: Linked as Kaya
        Pair->>PG: Store the session in the whatsmeow tables
        Pair-->>You: Done, after the first connection is up
    end
    opt The gateway was running before
        Make->>Compose: Start the gateway and wait until healthy
    end
```

*Figure 5. WhatsApp pairing with `make pair`. Pairing is a one-off command, not part of the running
service, so two clients never share one session.*

The session is stored in Postgres and survives restarts. The gateway's `/health` shows the
connection under `info.whatsapp`. To unlink, remove Kaya under Linked devices on the phone; the
gateway notices on its next connection, drops the session and reports `logged_out`.

## Development

Needs Go 1.26, make and Docker with Compose. Run everything from the repo root.

```sh
make install       # download the Go modules
make dev           # run core from source
make dev-gateway   # run the WhatsApp gateway from source
make db            # start only Postgres and apply migrations, for running services from source
make up            # build and run the whole stack in Docker, wait until healthy
make pair          # link Kaya to WhatsApp (QR code; PHONE=919876543210 for a pairing code)
make pair-dev      # pair from source against the db from make db
make media id=42   # download the file of message 42 (photo, voice note, document)
make logs          # follow logs from every service
make ps            # show the status of every service
make check-network # warn when packets are bigger than the internet link carries
make searxng-mac   # on a Mac: install and run SearXNG outside Docker, as a login item
make searxng-mac-stop  # on a Mac: stop SearXNG and remove the login item
make down          # stop the stack (data stays in DATA_DIR)
make migration name=add_tasks   # new empty migration in db/migrations
make migrate       # apply pending migrations
make rollback      # roll back the latest migration on the live db (asks first)
make format        # fix lint and formatting where possible
make test-db       # migrations and schema tests on a throwaway database
make check         # lint, test and build everything (what CI runs)
make help          # list every target
```

Copy `.env.example` to `.env` and fill in the required values first. Core run from source has web
search only when `WEB_SEARCH_URL` points at a SearXNG, for example `http://127.0.0.1:8888` after
`make searxng-mac`.

How the code is organised, and the standards every change follows:
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Testing

```sh
make check   # lint, test and build both services
```

Tests that need Postgres run when `TEST_DATABASE_URL` is set and are skipped otherwise (CI always
sets it). With `make db` running:

```sh
TEST_DATABASE_URL=postgres://kaya:kaya@localhost:5432/kaya make test
```

- **Schema tests.** `make test-db` needs the db container running (`make db` or `make up`). On a
  throwaway `kaya_schema_test` database it migrates, reruns (which must apply nothing), rolls back,
  reapplies and runs the SQL tests in `db/tests/`. It never touches your live database.
- **Contract tests.** Every sample in `contracts/samples/v1/` must pass or fail as its folder says,
  and every valid sample must round-trip through the Go types unchanged.
- **Golden tests.** The agent was first written in TypeScript. Before that code was deleted, it
  wrote what its functions return on made-up inputs into `core` testdata: token counts for every
  Unicode character, context packages, system prompts, WhatsApp formatting, masking of a few
  thousand messages and exact Groq requests. The Go tests must still match them exactly, so the
  files are the spec; change one only together with a deliberate change of behaviour.
- **Evals.** `make eval` scores how Kaya plans messages against a baseline, on recorded answers, with no key. See
  [`docs/EVALS.md`](docs/EVALS.md).
- **Live tests.** A few tests ask the real Groq (and, for web search, a real SearXNG) and check
  behaviour no fake can: tools are called when they should be, answers carry the right links and
  times, long answers split into short messages in sensible places, planted messages change
  nothing, no phone number reaches a search engine, and learning from your chats keeps the right
  facts and a dated note while skipping jokes, codes and other people's lives. They run
  only with the `live` build tag and a key, and wait between questions to stay inside Groq's free
  limits:

  ```sh
  cd core && GROQ_API_KEY=... go test -tags live -run TestLiveWebSearch -v ./internal/chat/
  ```

  `KAYA_SEARXNG_URL` points the web search test at a SearXNG (default `http://127.0.0.1:8888`).
- **CI.** [GitHub Actions](.github/workflows/ci.yml) runs core and gateway jobs against a real
  Postgres with pgvector, brings up the full Compose stack and runs the schema tests, and reviews
  dependency changes on pull requests.

Tests use made-up data, never real chats.

## Project status and roadmap

<!-- The single place for stage status in this README. -->

Kaya is built in 19 stages of small phases.

Status key: ✅ done · 🟨 in progress · ⬜ not started

| Stage | Delivers | Status |
|---|---|---|
| 0. Foundation | Monorepo, config, Compose stack, migrations, logging, health, provider interfaces | ✅ |
| 1. WhatsApp gateway | Contracts, pairing, live ingest, history sync, media, connection health, delivery to core and sending. Checked end to end against a real WhatsApp account. | ✅ |
| 2. Talking to Kaya | Self-chat command channel and built-in commands `/help`, `/status`, `/pause`, `/resume`. Checked on a real account. | ✅ |
| 3. Brain | Groq replies, lasting conversation memory, masking for cloud models, embeddings, search, answers from your chats, facts about you, tags and tasks, summaries. Checked on a real account. | ✅ |
| 4. Agent loop and safety | Tool calling, confirm-before-act, prompt-injection guard, alerts, any model by settings (built); alerts wait for their first real heads-up | 🟨 |
| 5. Voice notes | Transcription, spoken commands (built) | 🟨 |
| 6. Sending as you | Messages to contacts and groups after confirmation, with rate limits (built); auto-reply in chosen chats | 🟨 |
| 7. Web | Web search through SearXNG, reading pages from links or results, research answers comparing two sites (built); maps and directions | 🟨 |
| 8. Google | Connecting an account by asking, Calendar, Gmail, Drive, reading documents, Sheets with charts and summaries (built) | 🟨 |
| 8T. Tasks | Work run over days: goals and deadlines, chased until done (built); loops closed across channels, an action ledger, decision prompts, autonomy, weekly recap | 🟨 |
| 9. Documents | PPT and PDF from a topic or chat, uploaded to Drive | ⬜ |
| 10. Scheduler | Persistent jobs, plain-language schedules, reminders (built); morning brief | 🟨 |
| 11. Browser | Logged-in browser profile, browser tools, guardrails | ⬜ |
| 12. Ordering | Cart up to checkout, pay on "yes" with spending caps, order status | ⬜ |
| 13. Phone calls | Outbound calls with AI disclosure, transcript and summary | ⬜ |
| 14. Kaya as a contact | A second device on a spare number | ⬜ |
| 15. Hardening | Fallback alerts, regression test set, metrics and dashboards (Prometheus, Grafana) | ⬜ |
| 16. Home hosting | Linux host setup, GPU model, backups, move day | ⬜ |
| 17. Workstreams | GitHub watch, job search with a tracker, submissions with deck and deadline | ⬜ |

## Documentation

| Document | What it covers |
|---|---|
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Services, repo layout, how services talk, engineering standards |
| [docs/DECISIONS.md](docs/DECISIONS.md) | Every settled decision with its reason, plus open questions |
| [docs/GOOGLE.md](docs/GOOGLE.md) | Making your own Google OAuth client and connecting an account |
| [docs/PRIVACY.md](docs/PRIVACY.md) | What a running Kaya does with your data, and with Google data |
| [contracts/README.md](contracts/README.md) | The gateway and core contracts, and how to change them |

## Contributing

Kaya is a personal project built in public. Issues, questions and ideas are welcome. If you want to
send a pull request, keep it to one small, focused change and read
[CONTRIBUTING.md](CONTRIBUTING.md) first: run `make check`, sign off every commit, and never commit
`.env`, keys, WhatsApp sessions or real chat data.

## Security

Kaya reads private chats, so security reports are taken seriously. Please report vulnerabilities
privately through
[GitHub's private vulnerability reporting](https://github.com/dhananjay6561/kaya/security/advisories/new),
not in a public issue. Details are in [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)
