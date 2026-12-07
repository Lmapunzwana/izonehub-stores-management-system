package migrate_test

import (
	"context"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"testing"

	"github.com/izonehub/platform/internal/platform/migrate"
	"github.com/izonehub/platform/internal/testutil"
	"github.com/izonehub/platform/migrations"
)

// The real cutover: a database the Java/Flyway app already created and filled. The runner must not replay
// V1–V26, must apply V27+, and the backfills must reproduce the Java ownership rules and current balances.
func TestUpgradeOfAnExistingJavaDatabase(t *testing.T) {
	pool := testutil.NewBareDB(t)
	ctx := context.Background()
	re := regexp.MustCompile(`^V(\d+)__`)
	entries, _ := fs.ReadDir(migrations.FS, ".")
	type f struct {
		v    int
		name string
	}
	var legacy []f
	for _, e := range entries {
		if m := re.FindStringSubmatch(e.Name()); m != nil {
			if v, _ := strconv.Atoi(m[1]); v <= migrate.BaselineVersion {
				legacy = append(legacy, f{v, e.Name()})
			}
		}
	}
	sort.Slice(legacy, func(i, j int) bool { return legacy[i].v < legacy[j].v })
	for _, l := range legacy { // what Flyway did in production
		sql, _ := fs.ReadFile(migrations.FS, l.name)
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", l.name, err)
		}
	}
	seed := []string{
		`INSERT INTO store(id,created_at,name,type,location,active,closing) VALUES
		 ('00000000-0000-0000-0000-0000000000c1',now(),'Central','CENTRAL','Harare',true,false),
		 ('00000000-0000-0000-0000-0000000000a1',now(),'Site A','SITE','Bulawayo',true,false),
		 ('00000000-0000-0000-0000-0000000000b1',now(),'Site B','SITE','Mutare',true,false),
		 ('00000000-0000-0000-0000-0000000000d1',now(),'Closed','SITE','Gweru',false,false)`,
		`INSERT INTO app_users(id,created_at,full_name,email,password_hash,active,force_password_change,failed_login_attempts,locked,welcome_email_sent,assigned_store_id) VALUES
		 ('10000000-0000-0000-0000-000000000001',now(),'Admin','admin@x.com','h',true,false,0,false,true,NULL),
		 ('10000000-0000-0000-0000-000000000002',now(),'Central','central@x.com','h',true,false,0,false,true,NULL),
		 ('10000000-0000-0000-0000-000000000003',now(),'Mgr A','a@x.com','h',true,false,0,false,true,NULL),
		 ('10000000-0000-0000-0000-000000000004',now(),'Assigned B','b@x.com','h',true,false,0,false,true,'00000000-0000-0000-0000-0000000000b1'),
		 ('10000000-0000-0000-0000-000000000005',now(),'Project user','p@x.com','h',true,false,0,false,true,NULL),
		 ('10000000-0000-0000-0000-000000000006',now(),'Both roles','both@x.com','h',true,false,0,false,true,'00000000-0000-0000-0000-0000000000a1'),
		 ('10000000-0000-0000-0000-000000000007',now(),'Orphan','o@x.com','h',true,false,0,false,true,NULL)`,
		`UPDATE store SET manager_id='10000000-0000-0000-0000-000000000003' WHERE id='00000000-0000-0000-0000-0000000000a1'`,
		`INSERT INTO app_user_roles VALUES ('10000000-0000-0000-0000-000000000001','SYSTEM_ADMINISTRATOR'),('10000000-0000-0000-0000-000000000002','CENTRAL_STORE_MANAGER'),
		 ('10000000-0000-0000-0000-000000000003','SITE_STORE_MANAGER'),('10000000-0000-0000-0000-000000000004','SITE_STORE_MANAGER'),('10000000-0000-0000-0000-000000000005','SITE_STORE_MANAGER'),
		 ('10000000-0000-0000-0000-000000000006','SITE_STORE_MANAGER'),('10000000-0000-0000-0000-000000000006','CENTRAL_STORE_MANAGER'),('10000000-0000-0000-0000-000000000007','SITE_STORE_MANAGER')`,
		`INSERT INTO project(id,created_at,code,name,site_store_id,active) VALUES ('20000000-0000-0000-0000-000000000001',now(),'P1','P1','00000000-0000-0000-0000-0000000000b1',true)`,
		`INSERT INTO project_employees VALUES ('20000000-0000-0000-0000-000000000001','10000000-0000-0000-0000-000000000005')`,
		`INSERT INTO item(id,created_at,code,name,unit_of_measure,category,reorder_threshold,active) VALUES ('30000000-0000-0000-0000-000000000001',now(),'I1','Fuse','EA','ELEC',5,true)`,
		`INSERT INTO store_inventory(id,created_at,store_id,item_id,quantity_on_hand,quantity_in_transit,quantity_frozen,last_updated,quantity_damaged,quantity_reserved,quantity_consumed)
		 VALUES (gen_random_uuid(),now(),'00000000-0000-0000-0000-0000000000c1','30000000-0000-0000-0000-000000000001',100,10,2,now(),3,5,7)`,
	}
	for _, s := range seed {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}

	if err := migrate.Run(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Run(ctx, pool, migrations.FS); err != nil { // idempotent
		t.Fatal(err)
	}
	q := func(sql string) string {
		var s string
		if err := pool.QueryRow(ctx, sql).Scan(&s); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
		return s
	}
	if n := q(`SELECT count(*)::text FROM go_schema_migrations WHERE baseline`); n != strconv.Itoa(len(legacy)) {
		t.Fatalf("legacy versions must be recorded as baseline, not replayed: %s of %d", n, len(legacy))
	}
	if q(`SELECT count(*)::text FROM site`) != "4" || q(`SELECT count(*)::text FROM store WHERE site_id = id`) != "4" {
		t.Fatal("every store must map 1:1 to a site")
	}
	want := map[string]string{
		"a@x.com":       "SITE_STORE_MANAGER|Site A", // store.manager_id
		"admin@x.com":   "SYSTEM_ADMINISTRATOR|*",
		"b@x.com":       "SITE_STORE_MANAGER|Site B", // assigned_store_id
		"both@x.com":    "CENTRAL_STORE_MANAGER|*",   // site role subsumed by the central role, as in Java
		"central@x.com": "CENTRAL_STORE_MANAGER|*",
		"p@x.com":       "SITE_STORE_MANAGER|Site B", // via project_employees
	}
	rows, err := pool.Query(ctx, `SELECT u.email, g.role||'|'||COALESCE(s.name,'*') FROM access_grant g JOIN app_users u ON u.id=g.user_id LEFT JOIN site s ON s.id=g.site_id`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var e, g string
		_ = rows.Scan(&e, &g)
		got[e] = g
	}
	rows.Close()
	if len(got) != len(want) {
		t.Fatalf("grants: %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q want %q", k, got[k], v)
		}
	}
	if _, ok := got["o@x.com"]; ok {
		t.Error("a site manager owning nothing must get no access (Java: empty list)")
	}
	if q(`SELECT count(*)::text FROM v_ledger_drift`) != "0" {
		t.Fatal("opening balances must equal current balances")
	}
	// the Java app keeps working during the transition: it inserts stores without a site, and the ledger still records its writes
	if _, err := pool.Exec(ctx, `INSERT INTO store(id,created_at,name,type,location,active,closing) VALUES (gen_random_uuid(),now(),'Created by Java','SITE','X',true,false)`); err != nil {
		t.Fatalf("a store inserted the Java way must still work: %v", err)
	}
	if q(`SELECT count(*)::text FROM site WHERE name='Created by Java'`) != "1" {
		t.Fatal("the site must be created automatically")
	}
	if _, err := pool.Exec(ctx, `UPDATE store_inventory SET quantity_on_hand = quantity_on_hand - 10`); err != nil {
		t.Fatal(err)
	}
	if q(`SELECT ref_type FROM stock_movement ORDER BY id DESC LIMIT 1`) != "LEGACY" || q(`SELECT count(*)::text FROM v_ledger_drift`) != "0" {
		t.Fatal("Java writes must land in the ledger as LEGACY with no drift")
	}
	if _, err := pool.Exec(ctx, `UPDATE store_inventory SET quantity_on_hand = -1`); err == nil {
		t.Fatal("negative balances must now be impossible")
	}
}
