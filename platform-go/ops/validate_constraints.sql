-- Run only after data_audit.sql is clean (or findings are resolved with the owner).
ALTER TABLE store_inventory       VALIDATE CONSTRAINT store_inventory_nonneg_chk;
ALTER TABLE expected_receipt_line VALIDATE CONSTRAINT erl_nonneg_chk;
ALTER TABLE material_request_line VALIDATE CONSTRAINT mrl_nonneg_chk;
ALTER TABLE miv_line              VALIDATE CONSTRAINT miv_line_chk;
ALTER TABLE stock_return_line     VALIDATE CONSTRAINT srl_pos_chk;
ALTER TABLE low_stock_threshold   VALIDATE CONSTRAINT lst_nonneg_chk;
-- Cannot be NOT VALID; add once audit query 2 returns nothing:
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_grn_per_receipt ON goods_received_note (expected_receipt_id);
