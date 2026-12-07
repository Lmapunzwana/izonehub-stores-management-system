package stores

import (
	"context"
	"fmt"
	"strings"
)

// pageOf returns one page of JSON documents plus the total. `sel` is a select built like mrSelect (ends with
// "::text\n\tFROM <table> <alias> ..."); `where` may use $1 (all sites) and $2 (site ids) plus the extra args that follow.
func (s *Server) pageOf(ctx context.Context, sel, table, alias, where, tsCol string, args []any, page, size int) ([]byte, int, error) {
	const my = `my AS (SELECT id FROM store WHERE site_id::text = ANY($2::text[]))`
	var total int
	if err := s.pool.QueryRow(ctx, `WITH `+my+` SELECT count(*) FROM `+table+` `+alias+` WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	n := len(args)
	sel = strings.Replace(sel, "::text\n\tFROM", fmt.Sprintf("::text, %s.%s, %s.id\n\tFROM", alias, tsCol, alias), 1)
	q := fmt.Sprintf(`WITH %[1]s, pg AS (SELECT %[2]s.id FROM %[3]s %[2]s WHERE %[4]s ORDER BY %[2]s.%[5]s DESC, %[2]s.id DESC LIMIT $%[6]d OFFSET $%[7]d)
		SELECT COALESCE(jsonb_agg(j::jsonb ORDER BY ts DESC, id DESC),'[]')::text FROM (%[8]s JOIN pg ON pg.id = %[2]s.id) t(j, ts, id)`,
		my, alias, table, where, tsCol, n+1, n+2, sel)
	var b []byte
	err := s.pool.QueryRow(ctx, q, append(append([]any{}, args...), size, page*size)...).Scan(&b)
	return b, total, err
}
