package chat

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/content"
)

func TestCollectionDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	publish := func(name string) string {
		t.Helper()
		var key string
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			var err error
			key, err = content.Identity.Put(ctx, tx, []byte("Name: "+name+"\nColor: Blue\n"))
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "UPDATE chat_automation SET identity_key=$1", key)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	collect := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return content.Collect(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
	}
	key := publish("First")
	path := filepath.Join(content.Directory, key)
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	ageObservation := func() {
		t.Helper()
		if tag, err := db.Exec(ctx, "DELETE FROM content_orphans WHERE key=$1", key); err != nil || tag.RowsAffected() != 1 {
			t.Fatal("missing first observation", err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO content_orphans VALUES($1,$2)", key, old); err != nil {
			t.Fatal(err)
		}
	}
	publish("Second")
	collect()
	if _, err := content.Identity.Read(key); err != nil {
		t.Fatal("reader lost a just-withdrawn revision", err)
	}
	ageObservation()
	publish("First")
	publish("Second")
	collect()
	if _, err := content.Identity.Read(key); err != nil {
		t.Fatal("republication did not reset grace", err)
	}
	ageObservation()
	collect()
	if _, err := content.Identity.Read(key); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("orphan was not collected", err)
	}
}
