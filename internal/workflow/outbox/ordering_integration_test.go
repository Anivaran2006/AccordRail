package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// Seed precise PostgreSQL-clock states, including a legacy expired tail lease
// that a worker must not reclaim ahead of a retrying head.
func TestClaimBatchAggregateOrder(t *testing.T) {
	pool := openIntegrationPool(t)
	store := NewStore(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	agg := uniqueKey("ordered")
	add := func(stream, org string) string {
		t.Helper()
		var id string
		err := pool.QueryRow(ctx, `INSERT INTO outbox_events
 (event_type,aggregate_type,aggregate_id,organization_id,idempotency_key,payload,created_at)
 VALUES ('updated','agreement',$1,NULLIF($2,'')::uuid,gen_random_uuid()::text,'{}',date_trunc('day',now())-interval '1 day')
 RETURNING id::text`, stream, org).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), "DELETE FROM outbox_events WHERE id=$1", id); err != nil {
				t.Error(err)
			}
		})
		return id
	}
	update := func(query, id string) {
		t.Helper()
		tag, err := pool.Exec(ctx, query, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("update %s: %v (%v)", id, err, tag)
		}
	}
	// All three share created_at. UUID order must win even when the tail is due first.
	ids := []string{add(agg, ""), add(agg, ""), add(agg, "")}
	slices.Sort(ids)
	head, middle, tail := ids[0], ids[1], ids[2]
	update("UPDATE outbox_events SET next_attempt_at=now()-interval '1 hour' WHERE id=$1", tail)
	other := add(agg+"-other", "")
	tenant := add(agg, "10000000-0000-4000-8000-000000000001")
	// Two claimers race while a third transaction holds the first row.
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err = lock.Exec(ctx, "SELECT id FROM outbox_events WHERE id=$1 FOR UPDATE", head); err != nil {
		t.Fatal(err)
	}
	type result struct {
		events []Event
		err    error
	}
	results := make(chan result, 2)
	for i := range 2 {
		go func() {
			events, err := store.ClaimBatch(ctx, fmt.Sprintf("parallel-%d", i), time.Minute, 1)
			results <- result{events, err}
		}()
	}
	var got []string
	for range 2 {
		r := <-results
		if r.err != nil || len(r.events) != 1 {
			t.Fatalf("parallel claim: %v %v", r.events, r.err)
		}
		got = append(got, r.events[0].ID)
	}
	if !slices.Contains(got, other) || !slices.Contains(got, tenant) {
		t.Fatalf("independent claims: %v", got)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// Each call can take an entire batch. It must return at most one event from this stream.
	claim := func(want string) Event {
		t.Helper()
		rows, err := store.ClaimBatch(ctx, "ordered", time.Minute, 10)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && len(rows) == 0 {
			return Event{}
		}
		if want == "" || len(rows) != 1 || rows[0].ID != want {
			t.Fatalf("want %q, got %+v", want, rows)
		}
		return rows[0]
	}
	first := claim(head)
	claim("")
	if _, err := store.Fail(ctx, first, errors.New("retry"), time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	claim("")
	update(`UPDATE outbox_events SET status='processing',locked_by='old',attempts=1,
 locked_at=now()-interval '1 hour' WHERE id=$1`, middle)
	claim("")
	update("UPDATE outbox_events SET next_attempt_at=now() WHERE id=$1", head)
	retry := claim(head)
	if err := store.Ack(ctx, retry); err != nil {
		t.Fatal(err)
	}
	reclaimed := claim(middle)
	if reclaimed.Attempts != 2 {
		t.Fatalf("expected reclaimed lease, got %+v", reclaimed)
	}
	update(`UPDATE outbox_events SET locked_at=now()-interval '1 hour',attempts=max_attempts WHERE id=$1`, middle)
	claim(tail)
	if err := store.Ack(ctx, reclaimed); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale ack: %v", err)
	}
}
