package stores

// JSON documents are assembled inside Postgres: one query per response, no N+1, and exact control of shape.

func uref(col string) string {
	return "(SELECT jsonb_build_object('id',u.id,'fullName',u.full_name,'email',u.email) FROM app_users u WHERE u.id = " + col + ")"
}

func storeJSON(a string) string {
	return `jsonb_build_object('id',` + a + `.id,'createdAt',` + a + `.created_at,'name',` + a + `.name,'type',` + a + `.type,'location',` + a + `.location,
		'active',` + a + `.active,'closing',` + a + `.closing,'siteId',` + a + `.site_id,'manager',` + uref(a+".manager_id") + `)`
}

func itemJSON(a string) string {
	return `jsonb_build_object('id',` + a + `.id,'createdAt',` + a + `.created_at,'code',` + a + `.code,'name',` + a + `.name,'description',` + a + `.description,
		'unitOfMeasure',` + a + `.unit_of_measure,'category',` + a + `.category,'reorderThreshold',` + a + `.reorder_threshold,'active',` + a + `.active)`
}

// mrSelect returns one JSON document per material request; callers append WHERE / ORDER / LIMIT.
var mrSelect = `SELECT jsonb_build_object('id',m.id,'createdAt',m.created_at,'status',m.status,'rejectionReason',m.rejection_reason,
	'transferReason',m.transfer_reason,'requestingStore',` + storeJSON("rs") + `,'sourceStore',` + storeJSON("ss") + `,
	'project',jsonb_build_object('id',p.id,'code',p.code,'name',p.name),'raisedBy',` + uref("m.raised_by_id") + `,
	'approvedBy',` + uref("m.approved_by_id") + `,'centralApprovedBy',` + uref("m.central_approved_by_id") + `,
	'lines',(SELECT COALESCE(jsonb_agg(jsonb_build_object('id',l.id,'item',` + itemJSON("i") + `,'requestedQuantity',l.requested_quantity,
		'approvedQuantity',l.approved_quantity,'dispatchedQuantity',l.dispatched_quantity,'receivedQuantity',l.received_quantity)
		ORDER BY l.created_at, l.id),'[]'::jsonb) FROM material_request_line l JOIN item i ON i.id=l.item_id WHERE l.material_request_id=m.id))::text
	FROM material_request m JOIN store rs ON rs.id=m.requesting_store_id JOIN store ss ON ss.id=m.source_store_id JOIN project p ON p.id=m.project_id `

var receiptSelect = `SELECT jsonb_build_object('id',e.id,'createdAt',e.created_at,'supplierName',e.supplier_name,'expectedDate',e.expected_date,
	'status',e.status,'store',` + storeJSON("st") + `,'createdBy',` + uref("e.created_by_id") + `,
	'lineCount',(SELECT count(*) FROM expected_receipt_line x WHERE x.expected_receipt_id=e.id),
	'lines',(SELECT COALESCE(jsonb_agg(jsonb_build_object('id',l.id,'item',` + itemJSON("i") + `,'expectedQuantity',l.expected_quantity,
		'receivedQuantity',l.received_quantity,'condition',l.condition) ORDER BY l.created_at, l.id),'[]'::jsonb)
		FROM expected_receipt_line l JOIN item i ON i.id=l.item_id WHERE l.expected_receipt_id=e.id))::text
	FROM expected_receipt e JOIN store st ON st.id=e.store_id `
