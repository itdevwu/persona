-- Follow-up hardening for the Health authority guards (#39640). The first migration is frozen after #39597, so these
-- are new function names. The Manager's startup installer switches its explicitly named triggers to them; this
-- migration does not add triggers to existing tables and therefore stays expand-only.

-- Use an exact prefix boundary: "_" in a LIKE pattern is a wildcard and would protect unrelated settings keys.
CREATE OR REPLACE FUNCTION health_authority_setting_protected_v2(candidate text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT candidate IN (
        'health.intake',
        'health.items',
        'health.intake.water_reminder',
        'health.intake.water_import',
        'health.archive',
        'health.training_chat',
        'health.main_chat'
    ) OR left(candidate, length('health.workout.receipt.')) = 'health.workout.receipt.';
$$;

-- Same row admission semantics as v1, with the exact settings-key boundary.
CREATE OR REPLACE FUNCTION health_authority_write_guard_v2() RETURNS trigger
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
            IF NOT (health_authority_setting_protected_v2(OLD.key) OR health_authority_setting_protected_v2(NEW.key)) THEN
                RETURN NEW;
            END IF;
        ELSIF NOT health_authority_setting_protected_v2(setting_key) THEN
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

    IF host_chat AND authority_state = 'CLAIMED' THEN
        RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
    END IF;

    RAISE EXCEPTION 'health legacy writes are closed while authority is %', authority_state
        USING ERRCODE = '42501', DETAIL = 'Freeze or CLAIMED authority rejects old Health business writes.';
END;
$$;

-- TRUNCATE has no OLD/NEW row. Outside LEGACY it would erase protected history without a row-level trigger.
CREATE OR REPLACE FUNCTION health_authority_truncate_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    authority_state text;
BEGIN
    SELECT state INTO authority_state FROM health_authority WHERE singleton = 1 FOR KEY SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'health authority row is missing' USING ERRCODE = '55000';
    END IF;
    IF authority_state <> 'LEGACY' THEN
        RAISE EXCEPTION 'health legacy TRUNCATE is closed while authority is %', authority_state
            USING ERRCODE = '42501';
    END IF;
    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION health_authority_no_truncate() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'health authority singleton cannot be truncated' USING ERRCODE = '42501';
END;
$$;
