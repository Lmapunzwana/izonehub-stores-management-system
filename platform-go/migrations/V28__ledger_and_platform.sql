-- V28: append-only stock ledger written by trigger (so Java and Go both feed it), reservations,
-- idempotency, domain events, email outbox.

CREATE TABLE stock_movement (
    id          BIGSERIAL PRIMARY KEY,
    occurred_at TIMESTAMPTZ   NOT NULL DEFAULT now(),
    store_id    UUID          NOT NULL,      -- deliberately no FK: the ledger must outlive deleted stores
    item_id     UUID          NOT NULL,
    bucket      VARCHAR(16)   NOT NULL,
    delta       NUMERIC(19,4) NOT NULL,
    unit_cost   NUMERIC(19,4),
    ref_type    VARCHAR(32)   NOT NULL DEFAULT 'LEGACY',
    ref_id      UUID,
    actor_id    UUID,
    reason      VARCHAR(64),
    CONSTRAINT stock_movement_bucket_chk
        CHECK (bucket IN ('USABLE','RESERVED','IN_TRANSIT','DAMAGED','FROZEN','CONSUMED')),
    CONSTRAINT stock_movement_delta_chk CHECK (delta <> 0)
);
CREATE INDEX idx_movement_store_item ON stock_movement (store_id, item_id, occurred_at);
CREATE INDEX idx_movement_ref        ON stock_movement (ref_type, ref_id);

CREATE FUNCTION stock_movement_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'stock_movement is append-only'; END $$;
CREATE TRIGGER trg_stock_movement_immutable
    BEFORE UPDATE OR DELETE ON stock_movement
    FOR EACH ROW EXECUTE FUNCTION stock_movement_immutable();

-- Opening balances for everything already on the books.
INSERT INTO stock_movement (store_id, item_id, bucket, delta, ref_type, reason)
SELECT i.store_id, i.item_id, b.bucket, b.qty, 'OPENING', 'migration_opening_balance'
FROM store_inventory i
CROSS JOIN LATERAL (VALUES
    ('USABLE',     i.quantity_on_hand),
    ('RESERVED',   i.quantity_reserved),
    ('IN_TRANSIT', i.quantity_in_transit),
    ('DAMAGED',    i.quantity_damaged),
    ('FROZEN',     i.quantity_frozen),
    ('CONSUMED',   i.quantity_consumed)
) AS b(bucket, qty)
WHERE b.qty <> 0;

-- Every change to a balance row writes ledger rows. Go sets app.ref_type / app.ref_id / app.actor_id / app.reason
-- with SET LOCAL inside its transaction; the Java app sets nothing and is recorded as LEGACY.
CREATE FUNCTION trg_inventory_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    v_ref_type TEXT := COALESCE(NULLIF(current_setting('app.ref_type', true), ''), 'LEGACY');
    v_ref_id   UUID := NULLIF(current_setting('app.ref_id',   true), '')::uuid;
    v_actor    UUID := NULLIF(current_setting('app.actor_id', true), '')::uuid;
    v_reason   TEXT := NULLIF(current_setting('app.reason',   true), '');
    o_hand NUMERIC := 0; o_res NUMERIC := 0; o_tr NUMERIC := 0; o_dmg NUMERIC := 0; o_frz NUMERIC := 0; o_con NUMERIC := 0;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        o_hand := OLD.quantity_on_hand; o_res := OLD.quantity_reserved; o_tr := OLD.quantity_in_transit;
        o_dmg := OLD.quantity_damaged;  o_frz := OLD.quantity_frozen;   o_con := OLD.quantity_consumed;
    END IF;
    INSERT INTO stock_movement (store_id, item_id, bucket, delta, ref_type, ref_id, actor_id, reason)
    SELECT NEW.store_id, NEW.item_id, b.bucket, b.d, v_ref_type, v_ref_id, v_actor, v_reason
    FROM (VALUES
        ('USABLE',     NEW.quantity_on_hand    - o_hand),
        ('RESERVED',   NEW.quantity_reserved   - o_res),
        ('IN_TRANSIT', NEW.quantity_in_transit - o_tr),
        ('DAMAGED',    NEW.quantity_damaged    - o_dmg),
        ('FROZEN',     NEW.quantity_frozen     - o_frz),
        ('CONSUMED',   NEW.quantity_consumed   - o_con)
    ) AS b(bucket, d) WHERE b.d <> 0;
    RETURN NEW;
END $$;
CREATE TRIGGER trg_inventory_ledger
    AFTER INSERT OR UPDATE ON store_inventory
    FOR EACH ROW EXECUTE FUNCTION trg_inventory_ledger();

-- Nightly reconciliation: this view must be empty.
CREATE VIEW v_ledger_drift AS
SELECT i.store_id, i.item_id, b.bucket, b.balance, COALESCE(l.total, 0) AS ledger_total,
       b.balance - COALESCE(l.total, 0) AS drift
FROM store_inventory i
CROSS JOIN LATERAL (VALUES
    ('USABLE', i.quantity_on_hand), ('RESERVED', i.quantity_reserved), ('IN_TRANSIT', i.quantity_in_transit),
    ('DAMAGED', i.quantity_damaged), ('FROZEN', i.quantity_frozen), ('CONSUMED', i.quantity_consumed)
) AS b(bucket, balance)
LEFT JOIN (SELECT store_id, item_id, bucket, SUM(delta) AS total FROM stock_movement GROUP BY 1,2,3) l
       ON l.store_id = i.store_id AND l.item_id = i.item_id AND l.bucket = b.bucket
WHERE b.balance <> COALESCE(l.total, 0);

-- Reservations as records (replaces trusting a single counter).
CREATE TABLE reservation (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    store_id          UUID          NOT NULL REFERENCES store(id),
    item_id           UUID          NOT NULL REFERENCES item(id),
    ref_type          VARCHAR(32)   NOT NULL,
    ref_id            UUID          NOT NULL,
    quantity          NUMERIC(19,4) NOT NULL,
    released_quantity NUMERIC(19,4) NOT NULL DEFAULT 0,
    status            VARCHAR(16)   NOT NULL DEFAULT 'ACTIVE',
    created_at        TIMESTAMPTZ   NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ   NOT NULL DEFAULT now(),
    CONSTRAINT reservation_qty_chk    CHECK (quantity > 0 AND released_quantity >= 0 AND released_quantity <= quantity),
    CONSTRAINT reservation_status_chk CHECK (status IN ('ACTIVE','RELEASED','CONSUMED')),
    UNIQUE (ref_type, ref_id, store_id, item_id)
);
CREATE INDEX idx_reservation_store_item ON reservation (store_id, item_id) WHERE status = 'ACTIVE';

-- Existing counters become one legacy aggregate reservation each so the invariant holds from day one.
INSERT INTO reservation (store_id, item_id, ref_type, ref_id, quantity)
SELECT store_id, item_id, 'LEGACY_AGGREGATE', id, quantity_reserved
FROM store_inventory WHERE quantity_reserved > 0;

CREATE VIEW v_reservation_drift AS
SELECT i.store_id, i.item_id, i.quantity_reserved AS counter,
       COALESCE(r.held, 0) AS reservations_held, i.quantity_reserved - COALESCE(r.held, 0) AS drift
FROM store_inventory i
LEFT JOIN (SELECT store_id, item_id, SUM(quantity - released_quantity) AS held
           FROM reservation WHERE status = 'ACTIVE' GROUP BY 1,2) r
       ON r.store_id = i.store_id AND r.item_id = i.item_id
WHERE i.quantity_reserved <> COALESCE(r.held, 0);

CREATE TABLE idempotency_key (
    user_id         UUID         NOT NULL,
    key             VARCHAR(128) NOT NULL,
    route           VARCHAR(200) NOT NULL,
    request_hash    CHAR(64)     NOT NULL,
    response_status INTEGER,
    response_body   JSONB,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ  NOT NULL DEFAULT now() + interval '48 hours',
    PRIMARY KEY (user_id, key)
);
CREATE INDEX idx_idempotency_expiry ON idempotency_key (expires_at);

CREATE TABLE domain_event (
    id             BIGSERIAL PRIMARY KEY,
    occurred_at    TIMESTAMPTZ  NOT NULL DEFAULT now(),
    type           VARCHAR(64)  NOT NULL,
    aggregate_type VARCHAR(32)  NOT NULL,
    aggregate_id   UUID         NOT NULL,
    payload        JSONB        NOT NULL DEFAULT '{}'::jsonb,
    published_at   TIMESTAMPTZ
);
CREATE INDEX idx_domain_event_unpublished ON domain_event (id) WHERE published_at IS NULL;

CREATE TABLE email_outbox (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    to_address      VARCHAR(320) NOT NULL,
    subject         VARCHAR(500) NOT NULL,
    body_text       TEXT         NOT NULL,
    body_html       TEXT,
    priority        SMALLINT     NOT NULL DEFAULT 5,       -- 1 = login codes, 5 = normal, 9 = bulk
    status          VARCHAR(16)  NOT NULL DEFAULT 'PENDING',
    attempts        INTEGER      NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ  NOT NULL DEFAULT now(),
    last_error      TEXT,
    dedupe_key      VARCHAR(200) UNIQUE,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT now(),
    sent_at         TIMESTAMPTZ,
    CONSTRAINT email_outbox_status_chk CHECK (status IN ('PENDING','SENDING','SENT','FAILED'))
);
CREATE INDEX idx_email_outbox_due ON email_outbox (priority, next_attempt_at) WHERE status = 'PENDING';
