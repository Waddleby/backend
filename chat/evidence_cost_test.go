package chat

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// A turn reads the evidence when it starts and again when it is saved, under
// the sync clock. A connection from a new installation keeps plans it made when
// the tables were empty. Those once paired every topic with every message. Count
// what the real queries read, not how long they take.
func TestEvidenceCostDatabase(t *testing.T) {
	f := disposable(t)
	const topics, messages = 40, 2000
	fill := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.db.Exec(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	j := f.send("", "Compare the ferry trips.")
	j.attempt = "00000000000000000000000000000001"
	fill("INSERT INTO inference_attempts(id,job_id,kind,lease_at,inputs) VALUES($1,$2,'chat',now(),'[]')", j.attempt, j.id)
	conn, err := f.store.db.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	visited := func(read func(pgx.Tx) error) (rows int) {
		t.Helper()
		if err := pgx.BeginFunc(f.ctx, conn, func(tx pgx.Tx) error {
			if err := read(tx); err != nil {
				return err
			}
			return tx.QueryRow(f.ctx, "SELECT sum(coalesce(seq_tup_read,0)+coalesce(idx_tup_fetch,0)+coalesce(idx_scan,0)) FROM pg_stat_xact_user_tables").Scan(&rows)
		}); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	start := func(tx pgx.Tx) error { _, err := j.context(f.ctx, tx); return err }
	save := func(tx pgx.Tx) error { return j.checkReads(f.ctx, tx) }
	for range 10 {
		visited(start)
		visited(save)
	}
	fill(`INSERT INTO topics(id,slug,name,in_workspace,creation_reason) SELECT gen_random_uuid(),'trip-'||i,'Trip '||i,true,'Fixture' FROM generate_series(1,$1::int) i`, topics)
	fill(`WITH place AS (SELECT array_agg(id ORDER BY slug) AS ids FROM topics WHERE slug LIKE 'trip-%'), clock AS (
	  UPDATE sync_clock SET head=head+$1::int RETURNING head-$1::int AS base
	), sent AS (
	  INSERT INTO messages(id,topic_id,author,body) SELECT gen_random_uuid(),ids[1+i%cardinality(ids)],'owner','Message '||i FROM place,generate_series(1,$1::int) i RETURNING id
	) INSERT INTO chat_entries(message_id,seq,state) SELECT id,base+row_number() OVER (),'completed' FROM sent,clock`, messages)
	fill(`INSERT INTO project_changes(topic_id,message_id,label,detail,affected) SELECT topic_id,id,'Ferry','Before noon','{}' FROM messages WHERE body LIKE '%0'`)
	fill("INSERT INTO context_reads(attempt,source,signature,excerpt_start) SELECT $1,source,signature,1 FROM owner_evidence WHERE kind='decisions' LIMIT 20", j.attempt)
	for name, read := range map[string]func(pgx.Tx) error{"start": start, "save": save} {
		if n := visited(read); n > 40*messages {
			t.Errorf("%s visited %d rows for %d messages", name, n, messages)
		} else {
			t.Log(name, n)
		}
	}
}
