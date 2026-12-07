package stores

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
)

// Run with: LOADTEST=1 go test -run TestLoad -v ./internal/stores/
// Measures handler + database time in-process (no network), over a seeded database.
func TestLoad(t *testing.T) {
	if os.Getenv("LOADTEST") == "" {
		t.Skip("set LOADTEST=1")
	}
	e := newEnv(t)
	central, site := e.store("Central", "CENTRAL"), e.store("Site A", "SITE")
	e.project(site)
	uid, tokSite := e.user("sm@x.com", grant(security.RoleSite, site))
	_, tokCentral := e.user("cm@x.com", grant(security.RoleCentral, "*"))
	e.exec(`INSERT INTO item (id,created_at,code,name,unit_of_measure,category,reorder_threshold,active)
		SELECT gen_random_uuid(), now(), 'C'||g, 'Item '||g, 'EA', 'ELEC', 0, true FROM generate_series(1,2000) g`)
	e.exec(`INSERT INTO store_inventory (id,created_at,store_id,item_id,quantity_on_hand,quantity_in_transit,quantity_frozen,last_updated,quantity_damaged,quantity_reserved,quantity_consumed)
		SELECT gen_random_uuid(), now(), s.id, i.id, 1000000, 0,0, now(),0,0,0 FROM item i CROSS JOIN store s`)
	proj := e.scalar(`SELECT id::text FROM project LIMIT 1`)
	e.exec(`INSERT INTO material_request (id,created_at,requesting_store_id,source_store_id,status,raised_by_id,project_id,version)
		SELECT gen_random_uuid(), now() - (g||' seconds')::interval, $1::uuid, $2::uuid, 'COMPLETED', $3::uuid, $4::uuid, 0 FROM generate_series(1,20000) g`, site, central, uid, proj)
	e.exec(`INSERT INTO material_request_line (id,created_at,material_request_id,item_id,requested_quantity,approved_quantity,dispatched_quantity,received_quantity)
		SELECT gen_random_uuid(), now(), m.id, (SELECT id FROM item ORDER BY id LIMIT 1 OFFSET (n*37)%2000), 5,5,5,5 FROM material_request m CROSS JOIN generate_series(1,4) n`)
	e.exec(`ANALYZE`)
	item := e.scalar(`SELECT id::text FROM item LIMIT 1`)

	run := func(name string, workers, perWorker int, fn func(w, i int) int) {
		var mu sync.Mutex
		var lat []time.Duration
		bad := 0
		var wg sync.WaitGroup
		start := time.Now()
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < perWorker; i++ {
					s := time.Now()
					code := fn(w, i)
					d := time.Since(s)
					mu.Lock()
					lat = append(lat, d)
					if code >= 400 {
						bad++
					}
					mu.Unlock()
				}
			}(w)
		}
		wg.Wait()
		el := time.Since(start)
		sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
		p := func(q float64) time.Duration { return lat[int(float64(len(lat)-1)*q)].Round(10 * time.Microsecond) }
		fmt.Printf("%-44s %2d workers  %6.0f req/s   p50 %-8v p95 %-8v p99 %-8v errors %d\n", name, workers, float64(len(lat))/el.Seconds(), p(.5), p(.95), p(.99), bad)
	}
	fmt.Println("\nSeed: 20,000 material requests (80,000 lines), 2,000 items, 4,002 inventory rows")
	for _, w := range []int{1, 16} {
		run("GET /api/material-requests?size=20 (central)", w, 300, func(_, _ int) int { return e.do(tokCentral, "GET", "/api/material-requests?size=20", nil).Code })
		run("GET /api/material-requests?size=20 (site, scoped)", w, 300, func(_, _ int) int { return e.do(tokSite, "GET", "/api/material-requests?size=20", nil).Code })
	}
	run("GET /api/items (1000 rows, whole catalogue)", 8, 40, func(_, _ int) int { return e.do(tokCentral, "GET", "/api/items", nil).Code })
	run("GET /api/inventory/site-inventory (site)", 8, 200, func(_, _ int) int { return e.do(tokSite, "GET", "/api/inventory/site-inventory", nil).Code })
	body := map[string]any{"lines": []map[string]any{{"itemId": item, "quantity": 1}}}
	for _, w := range []int{1, 16, 64} {
		run("POST consume 1 unit, same hot row (write)", w, 150, func(_, _ int) int {
			return e.do(tokSite, "POST", "/api/stores/"+site+"/consume", body).Code
		})
	}
	run("POST consume, distinct items (write)", 32, 100, func(w, i int) int {
		it := e.scalar(`SELECT id::text FROM item OFFSET $1 LIMIT 1`, (w*100+i)%2000)
		return e.do(tokSite, "POST", "/api/stores/"+site+"/consume", map[string]any{"lines": []map[string]any{{"itemId": it, "quantity": 1}}}).Code
	})
	_ = ids.NewUUID
	e.assertNoDrift()
}
