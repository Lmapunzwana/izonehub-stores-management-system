-- V32: support for the remaining workflows.

-- Stock adjustments become a two-step document: raised (stock untouched) then applied. Existing rows were applied at once.
ALTER TABLE stock_adjustment ADD COLUMN status VARCHAR(32) NOT NULL DEFAULT 'APPLIED';
ALTER TABLE stock_adjustment ADD COLUMN applied_at TIMESTAMPTZ;
UPDATE stock_adjustment SET applied_at = created_at;
ALTER TABLE stock_adjustment ADD COLUMN source_count_line_id UUID;
ALTER TABLE stock_adjustment ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE stock_adjustment ADD CONSTRAINT stock_adjustment_status_chk CHECK (status IN ('PENDING_COUNTERSIGNATURE','APPLIED'));
CREATE INDEX idx_stock_adjustment_status ON stock_adjustment (status);
CREATE INDEX idx_stock_adjustment_created ON stock_adjustment (created_at DESC);
CREATE INDEX idx_stock_count_created ON stock_count (created_at DESC);
CREATE INDEX idx_stock_return_created ON stock_return (created_at DESC);
CREATE INDEX idx_miv_created ON material_issue_voucher (created_at DESC);

-- Server-side settings (the countersignature threshold used to be chosen by the caller, which defeated it).
CREATE TABLE app_setting (
    key        VARCHAR(100) PRIMARY KEY,
    value      TEXT        NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by UUID
);
INSERT INTO app_setting (key, value) VALUES ('adjustment.countersign_threshold', '0');

-- An overdue/escalation notice is sent once per discrepancy, however many replicas or hourly runs there are.
CREATE TABLE discrepancy_escalation (
    discrepancy_id UUID PRIMARY KEY REFERENCES discrepancy(id) ON DELETE CASCADE,
    escalated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE job_run (
    job_name     VARCHAR(80) PRIMARY KEY,
    last_run_at  TIMESTAMPTZ NOT NULL,
    last_run_day DATE
);

-- Step-up confirmation (an emailed code) for dangerous administrator actions such as the system reset.
CREATE TABLE admin_stepup (
    id          UUID PRIMARY KEY,
    user_id     UUID        NOT NULL REFERENCES app_users(id) ON DELETE CASCADE,
    purpose     VARCHAR(40) NOT NULL,
    salt        VARCHAR(32) NOT NULL,
    code_hash   CHAR(64)    NOT NULL,
    attempts    INTEGER     NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ
);
CREATE INDEX idx_admin_stepup_user ON admin_stepup (user_id, created_at DESC);
