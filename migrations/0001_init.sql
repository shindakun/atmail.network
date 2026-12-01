-- 0001_init: the atmaild schema (docs/0001-go-server-design.md §9.2,
-- docs/0005-m3-plan.md §4).
--
-- internal/db creates the `migrations` bookkeeping table before applying
-- anything. Once applied anywhere, this file is frozen: correct it with 0002.
--
-- The database holds server-local state. Mail lives in each account's store
-- space. The only mail content here is in send checkpoints.

-- One row per account this server operates.
CREATE TABLE accounts (
    id         TEXT PRIMARY KEY,           -- the API path segment, e.g. "alice"
    did        TEXT NOT NULL UNIQUE,
    mailbox    TEXT NOT NULL,
    store      TEXT NOT NULL,
    created_at INTEGER NOT NULL
);

-- The admission status of each sender, per account (docs/0007 §7).
CREATE TABLE senders (
    account    TEXT NOT NULL REFERENCES accounts(id),
    did        TEXT NOT NULL,
    status     TEXT NOT NULL CHECK (status IN ('known', 'blocked', 'screened')),
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (account, did)
);

-- Browser send requests and their checkpoints. A request ID with a different
-- fingerprint is a conflict. Rows older than 7 days after their last change
-- are deleted; deletion never publishes.
CREATE TABLE send_requests (
    account     TEXT NOT NULL REFERENCES accounts(id),
    id          TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    input       TEXT NOT NULL,              -- JSON of the request
    state       TEXT NOT NULL CHECK (state IN ('sending', 'sent', 'failed')),
    record_key  TEXT,
    error       TEXT,
    checkpoint  TEXT,                       -- JSON of atmail.SendCheckpoint
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (account, id)
);

-- Sync progress per mailbox: atmail.MailboxProgress as JSON.
CREATE TABLE mailbox_progress (
    mailbox    TEXT PRIMARY KEY,
    progress   TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);

-- The verified records of each writer's repo per mailbox: spaces.Baseline as
-- JSON (gap G8).
CREATE TABLE repo_mirrors (
    mailbox    TEXT NOT NULL,
    writer     TEXT NOT NULL,
    baseline   TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (mailbox, writer)
);
