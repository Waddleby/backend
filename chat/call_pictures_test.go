package chat

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestPictureLimitAndNotes(t *testing.T) {
	for _, tc := range []struct {
		starts []int
		over   bool
	}{
		{nil, false},
		{[]int{50_000, 0, 10_000, 20_000, 30_000, 40_000}, false},
		{[]int{0, 10_000, 20_000, 30_000, 40_000, 50_000, 59_999}, true},
		{[]int{0, 10_000, 20_000, 30_000, 40_000, 50_000, 60_000}, false},
		{[]int{0, 100_000, 101_000, 102_000, 103_000, 104_000, 105_000, 106_000}, true},
	} {
		if overPictureLimit(slices.Clone(tc.starts)) != tc.over {
			t.Error(tc.starts, "expected over", tc.over)
		}
	}
	var pictures []CallPicture
	for i := range 5 {
		pictures = append(pictures, CallPicture{Start: i * 61_000, Description: strings.Repeat("é", 300)}, CallPicture{Start: i})
	}
	notes := pictureNotes(pictures)
	for _, note := range notes {
		if len(note) > liveNote || !strings.HasPrefix(note, "Earlier pictures") {
			t.Error("note does not fit or lacks its warning", len(note))
		}
	}
	if len(notes) != 5 || !strings.Contains(notes[4], "[4:04] é") {
		t.Fatal("missing descriptions", len(notes))
	}
}

func picture(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 16, 16))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Follow pictures from the camera to an answer and out again.
func checkCallPictures(f workspaceFixture) {
	s, t, ctx := f.store, f.t, f.ctx
	fixture := investigationFixture{f}
	topic := fixture.topic("Router setup").ID
	call := newID()
	upload := func(start int, shade uint8) PictureUpload {
		return PictureUpload{ID: newID(), Start: start, Reason: "asked", ChatID: f.chat, TopicID: topic, Said: "This is the router in the hallway.", JPEG: picture(t, shade)}
	}
	put := func(call string, p PictureUpload, state string, want error) {
		t.Helper()
		got, err := s.SavePicture(ctx, call, p)
		if !errors.Is(err, want) || got != state && err == nil {
			t.Fatalf("upload is %q (%v), want %q (%v)", got, err, state, want)
		}
	}
	maintain := func() {
		t.Helper()
		if err := s.maintainPictures(ctx); err != nil {
			t.Fatal(err)
		}
	}
	list := func(call string) map[string]CallPicture {
		t.Helper()
		page, err := s.Pictures(ctx, call)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]CallPicture{}
		for _, p := range page.Pictures {
			found[p.ID] = p
		}
		return found
	}

	// During the call, before any record exists.
	router, replaced := upload(1000, 10), upload(2000, 20)
	put(call, router, "stored", nil)
	put(call, router, "stored", nil)
	changed := router
	changed.JPEG = picture(t, 11)
	put(call, changed, "", ErrConflict)
	put(newID(), router, "", ErrConflict)
	broken := upload(3000, 30)
	broken.JPEG = []byte("not a picture")
	put(call, broken, "", ErrWorkInvalid)

	const seen = "White router in the hallway. Its label reads WLAN-KESTREL."
	job := fixture.private("reflection")
	fixture.perform(job, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if r.File == nil || !bytes.Equal(r.File.JPEG, router.JPEG) || r.Memory != nil || !strings.Contains(r.History[0].Body, "router in the hallway") {
			t.Fatal("wrong picture evidence")
		}
		return turn.Answer{Final: `{"description":"` + seen + `"}`}
	})
	fixture.assertJob(job.id, "done")
	put(call, replaced, "stored", nil)
	if page, err := s.Pictures(ctx, call); err != nil || len(page.Pictures) != 2 || len(page.Notes) != 1 || !strings.Contains(page.Notes[0], "[0:01] "+seen) {
		t.Fatal("no notes for a long call", page, err)
	}

	// The record keeps the transcript even though one picture is missing.
	late := upload(9000, 40)
	record := CallRecord{ID: call, ChatID: f.chat, TopicID: topic, Seconds: 40, Video: 30, Turns: []CallTurn{},
		Pictures: []CallPicture{router.CallPicture, late.CallPicture}}
	crowded := record
	crowded.Pictures = nil
	for i := range 7 {
		crowded.Pictures = append(crowded.Pictures, upload(i*1000, 0).CallPicture)
	}
	if err := s.SaveCall(ctx, crowded); !errors.Is(err, ErrPictureLimit) {
		t.Fatal("accepted seven pictures in a minute", err)
	}
	for range 2 {
		if err := s.SaveCall(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := s.Call(ctx, call)
	if err != nil || saved.Video != 30 || len(saved.Pictures) != 2 || saved.Pictures[0].Description != seen || saved.Pictures[1].State != "expected" {
		t.Fatal("wrong pictures in the record", saved.Pictures, err)
	}
	put(call, replaced, "deleted", nil)
	put(call, upload(20_000, 50), "", ErrWorkChanged)
	put(call, late, "stored", nil)

	var waiting int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM agent_jobs WHERE version='call-picture' AND state='queued'").Scan(&waiting); err != nil || waiting != 1 {
		t.Fatal("a dropped picture still has work", waiting, err)
	}
	// The withdrawn picture's job must not reach the model. A description that
	// keeps failing leaves the picture itself.
	described := 0
	for {
		job, err := s.NextPrivate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if job == nil {
			before := described
			maintain()
			if job, err = s.NextPrivate(ctx); err != nil {
				t.Fatal(err)
			}
			if job == nil {
				if before != describeTries {
					t.Fatal("wrong number of attempts", before)
				}
				break
			}
		}
		fixture.perform(job, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			if r.File == nil || !bytes.Equal(r.File.JPEG, late.JPEG) {
				t.Fatal("described a withdrawn picture")
			}
			described++
			return turn.Answer{Final: "no JSON"}
		})
	}
	if got := list(call)[late.ID]; got.State != "undescribed" || got.Bytes != len(late.JPEG) {
		t.Fatal("lost an undescribed picture", got)
	}

	// Search reads descriptions. Only an opened result carries the image.
	const note = "The hallway router uses the network WLAN-KESTREL."
	ask := func(topic string, hits int, save bool) {
		t.Helper()
		j := f.send(topic, "Remember which network the router in the hallway uses.")
		s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err := r.Lookup(turn.SnapshotQuery{Source: "context/pictures", Query: "kestrel"})
			if err != nil || len(page.Hits) != hits {
				t.Fatalf("found %d pictures, want %d (%v)", len(page.Hits), hits, err)
			}
			a := turn.Answer{Final: "It is WLAN-KESTREL."}
			if hits == 0 {
				return a, nil
			}
			if page.Hits[0].Excerpt != seen || page.Hits[0].JPEG != nil {
				t.Fatal("search returned an image", page.Hits[0].Excerpt)
			}
			opened, err := r.Lookup(turn.SnapshotQuery{Source: "context/open", Query: page.Hits[0].Ref})
			if err != nil || len(opened.Hits) != 1 || !bytes.Equal(opened.Hits[0].JPEG, router.JPEG) {
				t.Fatal("cannot open the picture", err)
			}
			if save {
				a.Proposals = []agenttools.Proposal{{Tool: "save_memory", Section: "project", Detail: note}}
			}
			return a, nil
		}, nil)
	}
	notes := func() bool {
		t.Helper()
		m, err := readMemory(ctx, s.db, topic)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(m.Notes, func(n Note) bool { return n.Body == note })
	}
	ask("", 0, false)
	ask(topic, 1, true)
	if !notes() {
		t.Fatal("fixture saved no note", f.history(topic))
	}

	if err := s.DeletePictures(ctx, call, router.ID); err != nil {
		t.Fatal(err)
	}
	if notes() {
		t.Fatal("a note outlived its only source")
	}
	if _, err := s.Picture(ctx, call, router.ID); !errors.Is(err, ErrWorkChanged) {
		t.Fatal("deleted picture is readable", err)
	}
	put(call, router, "deleted", nil)
	ask(topic, 0, false)
	if data, err := s.Picture(ctx, call, late.ID); err != nil || !bytes.Equal(data, late.JPEG) {
		t.Fatal("deleted the wrong picture", err)
	}

	// A full account gives up its oldest picture first.
	other := newID()
	newest := upload(1000, 60)
	put(other, newest, "stored", nil)
	s.SetPictureLimit(int64(len(newest.JPEG)))
	maintain()
	s.SetPictureLimit(0)
	if len(list(call)) != 0 || len(list(other)) != 1 {
		t.Fatal("wrong picture made room", list(call), list(other))
	}
	if err := s.DeletePictures(ctx, other, ""); err != nil || len(list(other)) != 0 {
		t.Fatal("call still has pictures", err)
	}
	if job, err := s.NextPrivate(ctx); err != nil || job != nil {
		t.Fatal("deleted picture still has work", err)
	}
}
