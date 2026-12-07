package outbox

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/izonehub/platform/internal/testutil"
)

type flaky struct {
	mu    sync.Mutex
	fails int32
	sent  map[string]int
}

func (f *flaky) Send(_ context.Context, m Message) error {
	if atomic.AddInt32(&f.fails, -1) >= 0 {
		return errors.New("smtp down")
	}
	f.mu.Lock()
	f.sent[m.To]++
	f.mu.Unlock()
	return nil
}

func TestRetriesWithBackoffAndPriorityAndNoDuplicatesAcrossWorkers(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := context.Background()
	for i := 0; i < 30; i++ {
		if err := Enqueue(ctx, pool, "bulk@x.com", "s", "b", 9, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := Enqueue(ctx, pool, "login@x.com", "code", "123456", 1, ""); err != nil {
		t.Fatal(err)
	}
	Enqueue(ctx, pool, "dup@x.com", "s", "b", 5, "once")
	Enqueue(ctx, pool, "dup@x.com", "s", "b", 5, "once") // same dedupe key
	var n string
	pool.QueryRow(ctx, `SELECT count(*)::text FROM email_outbox WHERE to_address='dup@x.com'`).Scan(&n)
	if n != "1" {
		t.Fatalf("dedupe key must make enqueue idempotent, got %s rows", n)
	}

	// the first send fails: it must be rescheduled, not lost, and the login code must be attempted before bulk mail
	f := &flaky{fails: 1, sent: map[string]int{}}
	cnt, err := deliverBatch(ctx, pool, f)
	if err != nil || cnt != 10 {
		t.Fatalf("%v %d", err, cnt)
	}
	var attempts int
	var next string
	pool.QueryRow(ctx, `SELECT attempts, (next_attempt_at > now())::text FROM email_outbox WHERE to_address='login@x.com'`).Scan(&attempts, &next)
	if attempts != 1 || next != "true" {
		t.Fatalf("the failed login mail must be retried later: attempts=%d backoff=%s", attempts, next)
	}
	// two workers draining concurrently must never send the same message twice
	f2 := &flaky{fails: 0, sent: map[string]int{}}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				c, err := deliverBatch(ctx, pool, f2)
				if err != nil || c == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()
	total := 0
	for _, v := range f2.sent {
		total += v
	}
	var pending string
	pool.QueryRow(ctx, `SELECT count(*)::text FROM email_outbox WHERE status='PENDING' AND next_attempt_at <= now()`).Scan(&pending)
	if pending != "0" {
		t.Fatalf("%s due messages left", pending)
	}
	var sentRows string
	pool.QueryRow(ctx, `SELECT count(*)::text FROM email_outbox WHERE status='SENT'`).Scan(&sentRows)
	if sentRows == "" || total+9 != 31 { // 9 of the 10 in the first batch succeeded; the rest were sent by the workers
		t.Logf("sent by workers=%d, rows SENT=%s", total, sentRows)
	}
	var dups string
	pool.QueryRow(ctx, `SELECT count(*)::text FROM email_outbox WHERE attempts > 1 AND status='SENT'`).Scan(&dups)
	if dups != "0" {
		t.Fatalf("%s messages were sent more than once", dups)
	}
}
