-- Private structured record collections. D1 exposes no extension RPC; the
-- manager and database adapter own these rows. The stable data root remains
-- extension_storage_spaces.id, and a space with collection heads cannot be
-- removed by the pre-D2 deletion path.
CREATE TABLE extension_record_heads (
    space_id text NOT NULL
        REFERENCES extension_storage_spaces(id) ON DELETE RESTRICT,
    collection text COLLATE "C" NOT NULL
        CHECK (octet_length(collection) BETWEEN 1 AND 64),
    high_seq bigint NOT NULL DEFAULT 0 CHECK (high_seq >= 0),
    row_count bigint NOT NULL DEFAULT 0 CHECK (row_count >= 0),
    used_bytes bigint NOT NULL DEFAULT 0 CHECK (used_bytes >= 0),
    PRIMARY KEY (space_id, collection)
);

CREATE TABLE extension_records (
    space_id text NOT NULL,
    collection text COLLATE "C" NOT NULL,
    record_key text COLLATE "C" NOT NULL
        CHECK (octet_length(record_key) BETWEEN 1 AND 192),
    sort_key bytea NOT NULL
        CHECK (octet_length(sort_key) <= 256),
    seq bigint NOT NULL CHECK (seq > 0),
    value_bytes bytea NOT NULL
        CHECK (octet_length(value_bytes) <= 98304),
    PRIMARY KEY (space_id, collection, record_key),
    CONSTRAINT extension_records_seq UNIQUE (space_id, collection, seq),
    FOREIGN KEY (space_id, collection)
        REFERENCES extension_record_heads(space_id, collection) ON DELETE CASCADE
);

CREATE INDEX extension_records_order
    ON extension_records(space_id, collection, sort_key, record_key);

CREATE TABLE extension_record_batches (
    space_id text NOT NULL
        REFERENCES extension_storage_spaces(id) ON DELETE CASCADE,
    installed_at timestamptz NOT NULL,
    request_id text NOT NULL
        CHECK (octet_length(request_id) BETWEEN 1 AND 80),
    runtime text NOT NULL CHECK (octet_length(runtime) > 0),
    updated_at timestamptz NOT NULL,
    grant_digest bytea NOT NULL CHECK (octet_length(grant_digest) = 32),
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    part_count integer NOT NULL CHECK (part_count BETWEEN 1 AND 1024),
    op_count integer NOT NULL CHECK (op_count BETWEEN 1 AND 32768),
    total_bytes bigint NOT NULL CHECK (total_bytes BETWEEN 1 AND 67108864),
    next_part integer NOT NULL DEFAULT 0
        CHECK (next_part BETWEEN 0 AND part_count),
    part_hashes bytea NOT NULL DEFAULT ''::bytea
        CHECK (octet_length(part_hashes) = 32 * next_part),
    expires_at timestamptz NOT NULL,
    state text NOT NULL
        CHECK (state IN ('staging', 'committed')),
    result jsonb,
    PRIMARY KEY (space_id, installed_at, request_id),
    CHECK (
        result IS NULL OR (
            jsonb_typeof(result) = 'object'
            AND octet_length(result::text) <= 16384
        )
    ),
    CHECK ((state = 'committed') = (result IS NOT NULL)),
    CHECK ((state = 'committed') = (next_part = part_count))
);

CREATE INDEX extension_record_batches_expires
    ON extension_record_batches(expires_at);

CREATE TABLE extension_record_parts (
    space_id text NOT NULL,
    installed_at timestamptz NOT NULL,
    request_id text NOT NULL,
    part_index integer NOT NULL CHECK (part_index BETWEEN 0 AND 1023),
    body bytea NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 262144),
    PRIMARY KEY (space_id, installed_at, request_id, part_index),
    FOREIGN KEY (space_id, installed_at, request_id)
        REFERENCES extension_record_batches(space_id, installed_at, request_id)
        ON DELETE CASCADE
);
