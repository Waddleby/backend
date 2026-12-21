package chat

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"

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
	checkAttachmentClock(t, NewStore(db, SchedulePolicy{}, nil))
}

// Block publication exactly as an active content scan would. A writer in
// another conversation must still be able to acquire the sync clock.
func checkAttachmentClock(t *testing.T, s *Store) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var main string
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	raw := []byte("Synthetic meeting agenda")
	id := newID()
	part, _ := json.Marshal(FilePart{ID: id, ChatID: main, Topic: main, Data: raw})
	if _, err := s.FilePart(ctx, part, true); err != nil {
		t.Fatal(err)
	}
	collector, err := s.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := collector.Exec(ctx, "SELECT pg_advisory_xact_lock(811922)"); err != nil {
		_ = collector.Rollback(ctx)
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		cmd := Command{CommandID: id, Body: "Check agenda", File: &FileSpec{Name: "Agenda.txt", Size: len(raw), Digest: fmt.Sprintf("%x", sha256.Sum256(raw)), Kind: "text"}}
		_, err := s.Send(ctx, cmd, "")
		done <- err
	}()
	defer func() {
		_ = collector.Rollback(context.WithoutCancel(ctx))
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for {
		var waiting bool
		if err := collector.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_locks WHERE locktype='advisory' AND objid=811922 AND NOT granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
	}
	if _, err := collector.Exec(ctx, "SELECT head FROM sync_clock WHERE singleton FOR UPDATE NOWAIT"); err != nil {
		t.Fatal("attachment waiting under clock", err)
	}
}
