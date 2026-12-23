CREATE TABLE IF NOT EXISTS admin_webauthn_credentials (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    credential_id   BYTEA NOT NULL UNIQUE,
    -- opaque: serialized go-webauthn credential; only the hub server reads and verifies it
    credential_json JSONB NOT NULL CHECK (jsonb_typeof(credential_json) = 'object'),
    transports      TEXT[] NOT NULL DEFAULT '{}',
    backup_eligible BOOLEAN NOT NULL DEFAULT FALSE,
    backup_state    BOOLEAN NOT NULL DEFAULT FALSE,
    clone_warning   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_used_at    TIMESTAMPTZ
);
