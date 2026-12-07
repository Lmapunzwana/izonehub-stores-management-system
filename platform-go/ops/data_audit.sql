-- Run against a COPY of production before validating constraints. Every query should return zero rows;
-- anything else is a finding to review with the owner (never auto-fixed).
\echo '1. Negative balances'
SELECT id, store_id, item_id FROM store_inventory
WHERE quantity_on_hand < 0 OR quantity_reserved < 0 OR quantity_in_transit < 0
   OR quantity_damaged < 0 OR quantity_frozen < 0 OR quantity_consumed < 0;
\echo '2. More than one GRN for the same expected receipt (double confirmation)'
SELECT expected_receipt_id, count(*) FROM goods_received_note GROUP BY 1 HAVING count(*) > 1;
\echo '3. Completed receipts with no GRN, and GRNs on receipts that are not completed'
SELECT er.id, er.status FROM expected_receipt er LEFT JOIN goods_received_note g ON g.expected_receipt_id = er.id
WHERE (er.status IN ('COMPLETED','PARTIALLY_RECEIVED') AND g.id IS NULL)
   OR (er.status NOT IN ('COMPLETED','PARTIALLY_RECEIVED') AND g.id IS NOT NULL);
\echo '4. Returned more than issued on MIV lines'
SELECT id, miv_id, issued_quantity, returned_quantity FROM miv_line WHERE returned_quantity > issued_quantity;
\echo '5. Request lines where approved > requested, or dispatched > approved'
SELECT id, material_request_id FROM material_request_line WHERE approved_quantity > requested_quantity OR dispatched_quantity > approved_quantity;
\echo '6. Requests whose source and requesting store are the same'
SELECT id FROM material_request WHERE source_store_id = requesting_store_id;
\echo '7. Site managers who will have no site access after backfill'
SELECT u.email FROM app_user_roles r JOIN app_users u ON u.id = r.user_id
WHERE r.role = 'SITE_STORE_MANAGER' AND NOT EXISTS (SELECT 1 FROM access_grant g WHERE g.user_id = u.id);
\echo '8. Projects whose site store is a CENTRAL store, and stores shared by several projects'
SELECT p.code FROM project p JOIN store s ON s.id = p.site_store_id WHERE s.type = 'CENTRAL';
SELECT site_store_id, count(*) FROM project GROUP BY 1 HAVING count(*) > 1;
\echo '9. Discrepancies with no source (receipt, GRN, count or return)'
SELECT id FROM discrepancy WHERE receipt_id IS NULL AND grn_id IS NULL AND stock_count_id IS NULL AND stock_return_id IS NULL;
\echo '10. Stores closed or closing that still hold stock or in-transit quantities'
SELECT s.name, i.item_id FROM store s JOIN store_inventory i ON i.store_id = s.id
WHERE (NOT s.active OR s.closing) AND (i.quantity_on_hand > 0 OR i.quantity_in_transit > 0 OR i.quantity_reserved > 0);
\echo '11. Suppliers named differently on receipts (free-text spelling variants, case-insensitive duplicates)'
SELECT lower(trim(supplier_name)) AS n, count(DISTINCT supplier_name) FROM expected_receipt GROUP BY 1 HAVING count(DISTINCT supplier_name) > 1;
\echo '12. Ledger and reservation drift'
SELECT * FROM v_ledger_drift;
SELECT * FROM v_reservation_drift;
