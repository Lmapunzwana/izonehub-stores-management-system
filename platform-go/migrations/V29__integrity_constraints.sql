-- V29: non-negativity and optimistic-lock versions. CHECKs are added NOT VALID so existing rows are not
-- scanned or rejected; run ops/data_audit.sql, fix findings, then VALIDATE (see ops/validate_constraints.sql).

ALTER TABLE store_inventory        ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE material_request       ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE expected_receipt       ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE material_issue_voucher ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE stock_return           ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE stock_count            ADD COLUMN version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE discrepancy            ADD COLUMN version BIGINT NOT NULL DEFAULT 0;

ALTER TABLE store_inventory ADD CONSTRAINT store_inventory_nonneg_chk CHECK (
    quantity_on_hand >= 0 AND quantity_reserved >= 0 AND quantity_in_transit >= 0 AND
    quantity_damaged >= 0 AND quantity_frozen >= 0 AND quantity_consumed >= 0) NOT VALID;
ALTER TABLE expected_receipt_line  ADD CONSTRAINT erl_nonneg_chk CHECK (expected_quantity >= 0 AND received_quantity >= 0) NOT VALID;
ALTER TABLE material_request_line  ADD CONSTRAINT mrl_nonneg_chk CHECK (
    requested_quantity >= 0 AND approved_quantity >= 0 AND dispatched_quantity >= 0 AND received_quantity >= 0) NOT VALID;
ALTER TABLE miv_line               ADD CONSTRAINT miv_line_chk CHECK (
    issued_quantity >= 0 AND returned_quantity >= 0 AND returned_quantity <= issued_quantity) NOT VALID;
ALTER TABLE stock_return_line      ADD CONSTRAINT srl_pos_chk CHECK (quantity > 0) NOT VALID;
ALTER TABLE low_stock_threshold    ADD CONSTRAINT lst_nonneg_chk CHECK (threshold >= 0) NOT VALID;
