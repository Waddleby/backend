package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"

	"waddleby.local/waddleby/push"
)

func TestPresenceDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	cfg, err := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, cfg, nil)
	f := workspaceFixture{t: t, ctx: ctx, store: s}
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&f.chat); err != nil {
		t.Fatal(err)
	}
	f.complete(f.send("", "Make a list."), "Ready.")
	s.EnablePush()
	register := func(device, token, state string) {
		raw, _ := json.Marshal(map[string]any{"chatId": f.chat, "deviceId": device, "token": token, "zone": "UTC", "availability": state})
		if _, err := s.RegisterPush(ctx, raw); err != nil {
			t.Fatal(err)
		}
	}
	first, second := newID(), newID()
	a, b := strings.Repeat("ad", 32), strings.Repeat("cd", 32)
	// A new device ID with the same token must replace the previous registration.
	register(newID(), a, "idle")
	register(first, strings.ToUpper(a), "idle")
	var count int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM push_devices WHERE lower(token)=$1", a).Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate token after re-registration", count, err)
	}
	register(second, b, "active")
	enqueue := func(kind string) {
		if _, err := s.db.Exec(ctx, `INSERT INTO chat_push(message_id,device_id,kind)
 SELECT (SELECT id FROM messages WHERE topic_id=$1 AND author='assistant' ORDER BY created_at DESC LIMIT 1),id,$2 FROM push_devices`, f.chat, kind); err != nil {
			t.Fatal(err)
		}
	}
	var sent []string
	deliver := func() {
		if e := s.deliverOne(ctx, func(_ context.Context, alert push.Alert) push.Outcome {
			sent = append(sent, alert.Token)
			return push.Sent
		}); e != nil {
			t.Fatal(e)
		}
	}
	enqueue("update")
	deliver()
	deliver()
	if len(sent) != 1 || sent[0] != b {
		t.Fatal("active device did not win", len(sent))
	}
	register(first, a, "busy")
	register(second, b, "busy")
	enqueue("update")
	deliver()
	if len(sent) != 1 {
		t.Fatal("busy device interrupted")
	}
	if _, e := s.db.Exec(ctx, `UPDATE push_devices SET defer_until=now()-interval '1 minute' WHERE id=$1`, first); e != nil {
		t.Fatal(e)
	}
	deliver()
	if len(sent) != 2 || sent[1] != a {
		t.Fatal("expired signal held a message")
	}
	register(second, b, "")
	deliver()
	if len(sent) != 3 {
		t.Fatal("opt out suppressed updates")
	}
	register(second, b, "busy")
	enqueue("urgent")
	deliver()
	deliver()
	if len(sent) != 5 {
		t.Fatal("urgent alert deferred")
	}
	register(first, a, "active")
	register(second, b, "")
	enqueue("update")
	deliver()
	deliver()
	if len(sent) != 7 {
		t.Fatal("nonadaptive device lost its own notification")
	}
	raw, _ := json.Marshal(map[string]any{"chatId": f.chat, "deviceId": first, "token": "", "availability": "busy"})
	if _, err := s.RegisterPush(ctx, raw); err != ErrWorkInvalid {
		t.Fatal("invalid unregistration", err)
	}
	register(first, "", "")
	register(second, "", "")
}
