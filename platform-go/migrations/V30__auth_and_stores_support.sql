-- V30: passwordless auth tables and small supports for the Go services.

ALTER TABLE app_users ADD COLUMN token_version INTEGER NOT NULL DEFAULT 0;

-- A sign-in attempt: a 6-digit code and a magic-link token, both stored only as keyed hashes.
CREATE TABLE auth_challenge (
    id              UUID PRIMARY KEY,
    user_id         UUID        NOT NULL REFERENCES app_users(id) ON DELETE CASCADE,
    email           VARCHAR(320) NOT NULL,
    code_hash       CHAR(64)    NOT NULL,
    link_hash       CHAR(64)    NOT NULL UNIQUE,
    attempts        INTEGER     NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    consumed_at     TIMESTAMPTZ,
    ip              VARCHAR(64)
);
CREATE INDEX idx_auth_challenge_email ON auth_challenge (email, created_at DESC);

-- Refresh-token sessions. Rotated on every use; reuse of a rotated token revokes the whole family.
CREATE TABLE auth_session (
    id                UUID PRIMARY KEY,
    family_id         UUID        NOT NULL,
    user_id           UUID        NOT NULL REFERENCES app_users(id) ON DELETE CASCADE,
    refresh_hash      CHAR(64)    NOT NULL UNIQUE,
    device            VARCHAR(200),
    ip                VARCHAR(64),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    family_started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at        TIMESTAMPTZ NOT NULL,
    revoked_at        TIMESTAMPTZ,
    replaced_by       UUID
);
CREATE INDEX idx_auth_session_user   ON auth_session (user_id) WHERE revoked_at IS NULL;
CREATE INDEX idx_auth_session_family ON auth_session (family_id);

CREATE TABLE auth_event (
    id         BIGSERIAL PRIMARY KEY,
    at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    type       VARCHAR(40) NOT NULL,
    user_id    UUID,
    email      VARCHAR(320),
    ip         VARCHAR(64),
    detail     TEXT
);
CREATE INDEX idx_auth_event_user ON auth_event (user_id, at DESC);
