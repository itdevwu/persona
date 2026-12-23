-- Health data ownership (M1): one Manager-local selected source and one monotonic ownership epoch.
-- The row is deliberately seeded by the migration: a missing row is never treated as LEGACY by the runtime.
-- claim_evidence identifies the confirmed source/package and owner authorization. migration_checkpoint is the
-- restricted M4 progress object: migration_id, format_version, source_watermark, batch_cursor and digest.
-- Validate the two restricted JSON objects without a subquery in a CHECK (PostgreSQL forbids those).
CREATE OR REPLACE FUNCTION health_authority_json_keys_allowed(value jsonb, allowed text[]) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT jsonb_typeof(value) = 'object' AND NOT EXISTS (
        SELECT 1 FROM jsonb_object_keys(value) k WHERE NOT (k = ANY(allowed))
    );
$$;

CREATE TABLE IF NOT EXISTS health_authority (
    singleton             smallint PRIMARY KEY DEFAULT 1 CHECK (singleton = 1),
    state                 text NOT NULL DEFAULT 'LEGACY' CHECK (state IN ('LEGACY', 'FROZEN', 'CLAIMED')),
    epoch                 bigint NOT NULL DEFAULT 1 CHECK (epoch > 0),
    target_extension      text NOT NULL DEFAULT '',
    target_storage_key    text NOT NULL DEFAULT '',
    target_space_id       text NOT NULL DEFAULT '',
    installation_generation bigint NOT NULL DEFAULT 0,
    claim_evidence        jsonb NOT NULL DEFAULT '{}' CHECK (health_authority_json_keys_allowed(claim_evidence,
        ARRAY['source', 'package_version', 'package_digest', 'authorization_digest'])),
    migration_checkpoint  jsonb NOT NULL DEFAULT '{}' CHECK (health_authority_json_keys_allowed(migration_checkpoint,
        ARRAY['migration_id', 'format_version', 'source_watermark', 'batch_cursor', 'checksum_digest'])),
    failure_stage         text NOT NULL DEFAULT '' CHECK (char_length(failure_stage) <= 64),
    error_class           text NOT NULL DEFAULT '' CHECK (char_length(error_class) <= 64),
    updated_at            timestamptz NOT NULL DEFAULT now()
);

INSERT INTO health_authority (singleton, state, epoch)
VALUES (1, 'LEGACY', 1)
ON CONFLICT (singleton) DO NOTHING;

-- The trigger function is new (and therefore N-1-safe). CREATE TRIGGER statements for the existing tables are
-- installed idempotently by the Manager after migrations: while LEGACY this function only takes a shared lock and
-- returns, so an N-1 binary's writes and rolling upgrade keep working. FROZEN/CLAIMED make every protected old-business
-- DML fail, including SQL from a binary that knows nothing about this table. The row lock is also the drain barrier:
-- Freeze takes FOR UPDATE and therefore waits for every earlier writer's transaction to commit or roll back.
CREATE OR REPLACE FUNCTION health_authority_write_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    authority_state text;
    setting_key text;
    host_chat boolean := false;
BEGIN
    IF TG_TABLE_NAME = 'settings' THEN
        IF TG_OP = 'DELETE' THEN
            setting_key := OLD.key;
        ELSE
            setting_key := NEW.key;
        END IF;
        IF TG_OP = 'UPDATE' AND OLD.key IS DISTINCT FROM NEW.key THEN
            IF NOT (health_authority_setting_protected(OLD.key) OR health_authority_setting_protected(NEW.key)) THEN
                RETURN NEW;
            END IF;
        ELSIF NOT health_authority_setting_protected(setting_key) THEN
            RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
        END IF;

        host_chat := current_setting('persona.health_host_chat_write', true) = 'on'
            AND TG_OP IN ('INSERT', 'UPDATE')
            AND NEW.key IN ('health.training_chat', 'health.main_chat')
            AND (TG_OP <> 'UPDATE' OR OLD.key IN ('health.training_chat', 'health.main_chat'));
    END IF;

    SELECT state INTO authority_state
    FROM health_authority
    WHERE singleton = 1
    FOR KEY SHARE;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'health authority row is missing'
            USING ERRCODE = '55000', DETAIL = 'The Manager database has no health_authority singleton.';
    END IF;

    IF authority_state = 'LEGACY' THEN
        RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
    END IF;

    -- Only the two host-owned conversation pointers have a narrow exception, and only through the transaction-local
    -- capability set by PutHealthHostChatSetting. FROZEN still blocks them; CLAIMED permits this host path alone.
    IF host_chat AND authority_state = 'CLAIMED' THEN
        RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
    END IF;

    RAISE EXCEPTION 'health legacy writes are closed while authority is %', authority_state
        USING ERRCODE = '42501', DETAIL = 'Freeze or CLAIMED authority rejects old Health business writes.';
END;
$$;

-- Protect the ownership row itself. Epoch is monotonic; the only backward state edge is an unclaimed FROZEN abort.
CREATE OR REPLACE FUNCTION health_authority_row_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'health authority singleton cannot be deleted' USING ERRCODE = '42501';
    END IF;
    IF NEW.singleton <> 1 OR NEW.epoch < OLD.epoch THEN
        RAISE EXCEPTION 'health authority epoch cannot decrease' USING ERRCODE = '23514';
    END IF;
    IF NEW.state IS DISTINCT FROM OLD.state AND NEW.epoch <> OLD.epoch + 1 THEN
        RAISE EXCEPTION 'health authority transition must advance epoch by one' USING ERRCODE = '23514';
    END IF;
    IF NEW.state = OLD.state AND NEW.epoch <> OLD.epoch THEN
        RAISE EXCEPTION 'health authority checkpoint cannot advance epoch' USING ERRCODE = '23514';
    END IF;
    IF NOT (
        (OLD.state = 'LEGACY' AND NEW.state = 'FROZEN') OR
        (OLD.state = 'FROZEN' AND NEW.state IN ('LEGACY', 'CLAIMED')) OR
        (OLD.state = NEW.state AND NEW.state IN ('FROZEN', 'CLAIMED'))
    ) THEN
        RAISE EXCEPTION 'illegal health authority transition % -> %', OLD.state, NEW.state USING ERRCODE = '23514';
    END IF;
    IF OLD.state = 'CLAIMED' AND (
        NEW.target_extension IS DISTINCT FROM OLD.target_extension OR
        NEW.target_storage_key IS DISTINCT FROM OLD.target_storage_key OR
        NEW.target_space_id IS DISTINCT FROM OLD.target_space_id OR
        NEW.installation_generation IS DISTINCT FROM OLD.installation_generation
    ) THEN
        RAISE EXCEPTION 'claimed health target cannot be replaced' USING ERRCODE = '23514';
    END IF;
    NEW.updated_at := now();
    RETURN NEW;
END;
$$;

CREATE TRIGGER health_authority_row_guard BEFORE UPDATE OR DELETE ON health_authority
    FOR EACH ROW EXECUTE FUNCTION health_authority_row_guard();

CREATE OR REPLACE FUNCTION health_authority_setting_protected(candidate text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT candidate IN (
        'health.intake',
        'health.items',
        'health.intake.water_reminder',
        'health.intake.water_import',
        'health.archive',
        'health.training_chat',
        'health.main_chat'
    ) OR candidate LIKE 'health.workout.receipt.%';
$$;
