package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

// Replaying the manifest across a restart must not duplicate either the draft
// or a notification. A new cancellation invalidates even an approved send.
func checkFindings(t *testing.T, ctx context.Context, s *Store, chatID string) {
	for n, order := range []string{"mail first", "calendar first", "shadow", "lost receipt", "confirmed correction"} {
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
			account := connector.Account{ID: "google", User: user, Operations: []string{"create_email"}}
			ref := "RST-223"
			mail := connector.Resource{ID: "mail:m1", Version: "abc", State: "desk@example.org · Studio booking", Booking: &connector.BookingFact{Reference: ref, Day: "2027-03-03", Sender: "desk@example.org"}}
			event := connector.Resource{ID: "calendar:c1", Version: "def", State: "Studio A", Booking: &connector.BookingFact{Reference: ref, Day: "2027-03-04"}}
			cancel := connector.Resource{ID: "mail:m2", Version: "ghi", State: "The booking has been cancelled", Booking: &connector.BookingFact{Reference: ref, Withdrawn: true}}
			send := func(resources ...connector.Resource) {
				t.Helper()
				account.Resources = resources
				r, err := store.Exchange(ctx, connector.Call{Account: account, Read: &connector.Read{At: time.Now().UTC(), Status: "history"}})
				if err != nil || r.Write != nil {
					t.Fatal("intake", r, err)
				}
			}
			poll := func() connector.Result {
				r, err := store.Exchange(ctx, connector.Call{Account: account, Heartbeat: true})
				if err != nil {
					t.Fatal(err)
				}
				return r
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
				t.Fatalf("draft count %d, notices %d", count, notices)
			}
			draft := f.snapshot().Requests[0]
			if !draft.CanReview || draft.Proposal.Tool != "booking_draft" || !strings.Contains(draft.Proposal.Confirmed, "3 March") || !strings.Contains(draft.Proposal.Calendar, "4 March") {
				t.Fatal("missing both source dates", draft)
			}
			if n == 1 {
				// A quiet finding resolves before release. Its original draft
				// is withdrawn, including the waiting brief item.
				event.Version = "changed"
				event.Booking.Day = mail.Booking.Day
				send(event, mail)
				var waiting bool
				if err = s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM brief_items WHERE source_id=$1)`, draft.ID).Scan(&waiting); err != nil || waiting || f.snapshot().Requests[0].State != "cancelled" {
					t.Fatal("stale brief", waiting, err)
				}
				return
			}
			f.do(WorkChange{Action: "edit_draft", Target: draft.ID, Rev: 1, Title: "Studio A", Answer: "Could we confirm the fourth?"}, nil)
			f.do(WorkChange{Action: "review_booking", Target: draft.ID, Rev: 1}, ErrWorkChanged)
			action := f.do(WorkChange{Action: "review_booking", Target: draft.ID, Rev: 2}, nil).Requests[0]
			if action.Proposal.Detail != "Could we confirm the fourth?" || action.Proposal.Destination != "desk@example.org" || len(action.Digest) != 64 || poll().Write != nil {
				t.Fatal("review changed or executed", action)
			}
			f.do(WorkChange{Action: "confirm_write", Target: action.ID, Digest: action.Digest}, nil)
			if result := poll(); !result.Refresh || result.Write != nil {
				t.Fatal("claimed without post-approval refresh", result)
			}
			if n == 4 {
				send(mail, event)
				if w := poll().Write; w == nil || w.ID != action.ID || w.Goal == "" || w.FollowUp == "" {
					t.Fatal("no correction tracking")
				}
				_, err := store.Exchange(ctx, connector.Call{Account: account, Heartbeat: true, Receipt: &connector.Receipt{ID: action.ID, Outcome: "completed", Thread: "thread", Sent: "sent"}})
				if err != nil {
					t.Fatal(err)
				}
				check := func(state string) {
					t.Helper()
					for _, v := range f.snapshot().Commitments {
						if v.WriteID == action.ID && v.State == state && (state != "done" || strings.Contains(v.Evidence, "2027-03-04")) {
							return
						}
					}
					t.Fatal("correction should be", state)
				}
				check("waiting")
				send(event)
				check("waiting")
				mail.Booking.Day = event.Booking.Day
				mail.Version = "corrected"
				send(event, mail)
				check("done")
				if poll().Write != nil {
					t.Fatal("resolution sent another message")
				}
				return
			}
			if n == 3 {
				send(mail, event)
				run, stop := context.WithTimeout(ctx, 4*time.Second)
				defer stop()
				var sends, lost int
				client := connector.Client{Account: account, Exchange: func(ctx context.Context, call connector.Call) (connector.Result, error) {
					if call.Receipt != nil {
						lost++
						stop()
						return connector.Result{}, errors.New("receipt dropped after provider accepted the message")
					}
					call.Heartbeat = true
					call.Account.Resources = nil
					return store.Exchange(ctx, call)
				}}
				err := client.Run(run, func(_ context.Context, w connector.Write) connector.Receipt {
					if w.ID != action.ID || w.Digest != action.Digest || w.Body != "Could we confirm the fourth?" {
						t.Fatal("wrong write", w)
					}
					sends++
					return connector.Receipt{Outcome: "completed"}
				})
				if err != nil || sends != 1 || lost != 1 {
					t.Fatal("receipts", err, sends, lost)
				}
				store = NewStore(s.db, policy, nil)
				_, err = s.db.Exec(ctx, `UPDATE connector_writes SET changed_at=now()-interval '90 seconds' WHERE request_id=$1`, action.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err = store.expireConnectors(ctx); err != nil {
					t.Fatal(err)
				}
				if poll().Write != nil || f.snapshot().Requests[0].Delivery != "unknown" {
					t.Fatal("unconfirmed receipt allowed a resend")
				}
				f.do(WorkChange{Action: "confirm_write", Target: action.ID, Digest: action.Digest}, ErrWorkChanged)
				return
			}
			send(mail, event, cancel)
			if poll().Write != nil || f.snapshot().Requests[0].Delivery != "expired" {
				t.Fatal("new cancellation did not revoke approval")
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
