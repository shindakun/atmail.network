-- 0002_oauth: OAuth sign-in, browser sessions, notification registrations,
-- and rate counters (docs/0008-m4-plan.md §5).
--
-- Columns named "data" and "token" hold values sealed with the key file
-- (internal/auth). The key never enters the database.

-- Dev accounts come from the -dev-accounts file. OAuth accounts sign in.
-- An OAuth account has an empty mailbox and store until onboarding ends.
ALTER TABLE accounts ADD COLUMN handle TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN mode TEXT NOT NULL DEFAULT 'dev'
    CHECK (mode IN ('dev', 'oauth'));
ALTER TABLE accounts ADD COLUMN status TEXT NOT NULL DEFAULT 'active'
    CHECK (status IN ('active', 'signed_out', 'mailbox_deleted'));

-- indigo ClientSessionData: tokens and the DPoP key.
CREATE TABLE oauth_sessions (
    did        TEXT NOT NULL,
    session_id TEXT NOT NULL,
    data       BLOB NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (did, session_id)
);

-- indigo AuthRequestData: the PKCE verifier and the DPoP key of a sign-in in
-- progress.
CREATE TABLE oauth_requests (
    state      TEXT PRIMARY KEY,
    data       BLOB NOT NULL,
    expires_at INTEGER NOT NULL
);

-- Browser sessions. The cookie holds 32 random bytes; this table keeps their
-- SHA-256.
CREATE TABLE web_sessions (
    id_hash          BLOB PRIMARY KEY,
    did              TEXT NOT NULL,
    oauth_session_id TEXT NOT NULL,
    created_at       INTEGER NOT NULL,
    expires_at       INTEGER NOT NULL
);
CREATE INDEX web_sessions_did ON web_sessions (did);

-- One notification registration per mailbox. token_mac is an HMAC of the
-- token, for lookup.
CREATE TABLE notify_registrations (
    mailbox       TEXT PRIMARY KEY,
    token         BLOB NOT NULL,
    token_mac     BLOB NOT NULL UNIQUE,
    endpoint      TEXT NOT NULL,
    registered_at INTEGER
);

-- Fixed-window counters for the G26 rate limits.
CREATE TABLE rate_counters (
    key          TEXT NOT NULL,
    window_start INTEGER NOT NULL,
    count        INTEGER NOT NULL,
    PRIMARY KEY (key, window_start)
);
