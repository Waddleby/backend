package chat

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

// Replaying the manifest across a restart must not duplicate the question or
// its notification. A new cancellation withdraws it.
func checkFindings(t *testing.T, ctx context.Context, s *Store, chatID string) {
	for n, order := range []string{"mail first", "calendar first", "shadow", "declined", "cancelled booking"} {
		t.Run(order, func(t *testing.T) {
			policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
			if n == 1 {
				minute := time.Now().UTC().Hour()*60 + time.Now().UTC().Minute()
				policy.start, policy.end = (minute+1430)%1440, (minute+10)%1440
			}
			store := NewStore(s.db, policy, nil)
			f := workspaceFixture{t, ctx, store, chatID}
			if f.snapshot().Paused {
				f.do(WorkChange{Action: "resume"}, nil)
			}
			mode := "active"
			if n == 2 {
				mode = "shadow"
			}
			if err := store.ConfigureBookings(mode); err != nil {
				t.Fatal(err)
			}
			user := fmt.Sprintf("studio%d@example.org", n)
			account := connector.Account{ID: "google", User: user}
			ref := "RST-223"
			mail := connector.Resource{ID: "mail:m1", Version: "abc", State: "desk@example.org · Studio booking", Booking: &connector.BookingFact{Reference: ref, Day: "2027-03-03", Sender: "desk@example.org"}}
			event := connector.Resource{ID: "calendar:c1", Version: "def", State: "Studio A", Booking: &connector.BookingFact{Reference: ref, Day: "2027-03-04"}}
			cancel := connector.Resource{ID: "mail:m2", Version: "ghi", State: "The booking has been cancelled", Booking: &connector.BookingFact{Reference: ref, Withdrawn: true}}
			send := func(resources ...connector.Resource) {
				t.Helper()
				account.Resources = resources
				_, err := store.Exchange(ctx, connector.Call{Account: account, Read: &connector.Read{At: time.Now().UTC(), Status: "history"}})
				if err != nil {
					t.Fatal("intake", err)
				}
			}
			if n == 1 {
				send(event)
			} else {
				send(mail)
			}
			send(mail, event)
			store = NewStore(s.db, policy, nil)
			if err := store.ConfigureBookings(mode); err != nil {
				t.Fatal(err)
			}
			f.store = store
			send(event, mail)
			var count, notices int
			err := s.db.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE d.outcome='delivered') FROM booking_reviews v LEFT JOIN notice_decisions d ON d.source_id=v.request_id WHERE v.account=$1`, user).Scan(&count, &notices)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "shadow" {
				if count != 0 {
					t.Fatal("shadow delivered", count)
				}
				return
			}
			want := 1
			if n == 1 {
				want = 0
			}
			if count != 1 || notices != want {
				t.Fatalf("question count %d, notices %d", count, notices)
			}
			asked := f.snapshot().Requests[0]
			if c := asked.Proposal.Choices; asked.Proposal.Tool != "ask_feedback" || len(c) != 2 || !strings.Contains(c[0], "3 March") || !strings.Contains(c[1], "4 March") {
				t.Fatal("missing both source dates", asked)
			}
			if n == 1 {
				// A quiet finding resolves before release. Its question
				// is withdrawn, including the waiting brief item.
				event.Version = "changed"
				event.Booking.Day = mail.Booking.Day
				send(event, mail)
				var waiting bool
				if err = s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM brief_items WHERE source_id=$1)`, asked.ID).Scan(&waiting); err != nil || waiting || f.snapshot().Requests[0].State != "cancelled" {
					t.Fatal("stale brief", waiting, err)
				}
				return
			}
			if n == 3 {
				// Declined once, it stays closed while the facts are the same.
				f.do(WorkChange{Action: "decline", Target: asked.ID}, nil)
				send(event, mail)
				if again := f.snapshot().Requests[0]; again.ID != asked.ID || again.State != "declined" {
					t.Fatal("asked again", again)
				}
				return
			}
			send(mail, event, cancel)
			if f.snapshot().Requests[0].State != "cancelled" {
				t.Fatal("still asks about a cancelled booking")
			}
		})
	}
}

func TestBookingIdentity(t *testing.T) {
	// Same studio and date, two reservations. No venue or date joins.
	fact := func(id, ref, date string) connector.Resource {
		return connector.Resource{ID: id, State: "Studio", Version: "1", Booking: &connector.BookingFact{Reference: ref, Day: date}}
	}
	s := connector.Account{ID: "google", User: "one", Resources: []connector.Resource{
		fact("mail:1", "STUDIO1", "2027-03-03"), fact("calendar:1", "STUDIO1", "2027-03-04"),
		fact("mail:2", "STUDIO2", "2027-03-03"), fact("calendar:2", "STUDIO2", "2027-03-03"),
	}}
	partial := s
	partial.Resources = s.Resources[:1]
	if bookingMatches(partial)["STUDIO1"].state() != "unverified" {
		t.Fatal("unverified booking")
	}
	partial.Resources = append(slices.Clone(s.Resources), fact("calendar:3", "STUDIO1", "2027-03-04"))
	if bookingMatches(partial)["STUDIO1"].state() != "ambiguous" {
		t.Fatal("duplicate calendar permitted draft")
	}
	g := bookingMatches(s)
	if len(g) != 2 || g["STUDIO1"].state() != "conflict" || g["STUDIO2"].state() != "matched" {
		t.Fatal("merged similar bookings")
	}
	slices.Reverse(s.Resources)
	if !slices.Equal(bookingMatches(s)["STUDIO1"].members, g["STUDIO1"].members) {
		t.Fatal("order changed membership")
	}
	s.Resources = append(s.Resources, fact("mail:3", "STUDIO1", "2027-03-04"))
	if bookingMatches(s)["STUDIO1"].state() != "ambiguous" {
		t.Fatal("second confirmation failed to block draft")
	}
	s.Resources[4].Booking.Withdrawn = true
	if bookingMatches(s)["STUDIO1"].state() != "withdrawn" {
		t.Fatal("missed cancellation")
	}
}

func BenchmarkBookingMatches(b *testing.B) {
	s := connector.Account{ID: "google", User: "one"}
	for i := range 1000 {
		r := connector.Resource{ID: fmt.Sprintf("mail:%d", i), Version: "1"}
		if i%10 < 2 {
			if i%10 == 0 {
				r.ID = fmt.Sprintf("calendar:%d", i)
			}
			r.Booking = &connector.BookingFact{Reference: fmt.Sprintf("AB%04d", i/10), Day: "2027-03-03"}
		}
		s.Resources = append(s.Resources, r)
	}
	b.ReportAllocs()
	for b.Loop() {
		if len(bookingMatches(s)) != 100 {
			b.Fatal("lost reference")
		}
	}
}
