-- Expand-only FIDO2 / WebAuthn credentials for the hub admin console (docs/operations/admin.md).
CREATE TABLE IF NOT EXISTS admin_webauthn_credentials (
    id text PRIMARY KEY,
    credential_id bytea NOT NULL UNIQUE,
    name text NOT NULL DEFAULT '',
    credential_json jsonb NOT NULL,
    sign_count bigint NOT NULL DEFAULT 0,
    clone_warning boolean NOT NULL DEFAULT false,
    transports text[] NOT NULL DEFAULT '{}'::text[],
    backup_eligible boolean NOT NULL DEFAULT false,
    backup_state boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
