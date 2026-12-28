package chat

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

// The comparison is a diagnostic. Two dates for one booking must never reach
// the owner through it.
func checkFindings(t *testing.T, ctx context.Context, s *Store) {
	policy, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	store := NewStore(s.db, policy, nil)
	fact := func(id, day string) connector.Resource {
		return connector.Resource{ID: id, Version: "1", State: "Studio", Booking: &connector.BookingFact{Reference: "RST-223", Day: day}}
	}
	a := connector.Account{ID: "google", User: "studio@example.org", Resources: []connector.Resource{fact("mail:1", "2027-03-03")}}
	for range 2 {
		if _, err := store.Exchange(ctx, connector.Call{Account: a, Read: &connector.Read{At: time.Now().UTC(), Status: "history"}}); err != nil {
			t.Fatal(err)
		}
		a.Resources = append(a.Resources[:1], fact("calendar:1", "2027-03-04"))
	}
	var state string
	var asked bool
	if err := s.db.QueryRow(ctx, `SELECT state,draft_id IS NOT NULL OR EXISTS(SELECT FROM booking_reviews v WHERE v.account=f.account)
		FROM booking_findings f WHERE account=$1`, a.User).Scan(&state, &asked); err != nil || state != "conflict" || asked {
		t.Fatal(state, asked, err)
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
