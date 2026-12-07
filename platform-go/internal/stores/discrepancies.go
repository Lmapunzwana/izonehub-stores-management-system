package stores

import (
	"errors"
	"net/http"
	"strings"

	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5"
)

const discJSON = `jsonb_build_object('id',d.id,'createdAt',d.created_at,'status',d.status,'source',` + discSource + `,
	'reference',COALESCE(g.reference_number, left(mr.id::text,8)),'storeId',` + discStore + `,'item',` + "jsonb_build_object('id',i.id,'code',i.code,'name',i.name)" + `,
	'expectedQuantity',d.dispatched_quantity,'receivedQuantity',d.received_quantity,'frozenQuantity',d.frozen_quantity,
	'resolvedAt',d.resolved_at,'resolutionNotes',d.resolution_notes)`

func (s *Server) listDiscrepancies(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	sc := scopeFor(claims(r), security.PermDiscRead)
	status := strings.ToUpper(r.URL.Query().Get("status"))
	scope := `(` + `$1::boolean OR g.store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])) OR mr.source_store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])) OR mr.requesting_store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])) OR sc.store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[]))` + `) AND ($3::text = '' OR d.status = $3::text)`
	var total int
	if err := s.pool.QueryRow(r.Context(), `SELECT count(*) FROM `+discFrom+` WHERE `+scope, sc.All, sc.Sites, status).Scan(&total); err != nil {
		return err
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(j::jsonb ORDER BY ts DESC),'[]')::text FROM (SELECT `+discJSON+`, d.created_at FROM `+discFrom+` WHERE `+scope+
		` ORDER BY d.created_at DESC, d.id LIMIT $4 OFFSET $5) t(j, ts)`, sc.All, sc.Sites, status, size, page*size).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) getDiscrepancy(w http.ResponseWriter, r *http.Request) error {
	sc := scopeFor(claims(r), security.PermDiscRead)
	var b []byte
	err := s.pool.QueryRow(r.Context(), `SELECT `+discJSON+`::text FROM `+discFrom+` WHERE d.id=$3::uuid AND ($1::boolean OR g.store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])) OR mr.source_store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])) OR mr.requesting_store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])) OR sc.store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])))`,
		sc.All, sc.Sites, r.PathValue("id")).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NotFound("Discrepancy not found")
	}
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}
