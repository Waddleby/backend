package chat

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// The reader decides what a document means. Compare only explicit typed
// facts. The same reference can carry several cumulative payment updates.
func combineRecord(old, update agenttools.Record) (agenttools.Record, string) {
	v := update
	v.Quotes = nil // kept on the source reading, never copied to another version
	v.Question, v.Previous, v.Task, v.Commitment, v.Expense = "", "", "", "", ""
	v.Correction = false
	v.PriceSource = ""
	if old.Title == "" {
		return v, ""
	}
	v.Milestone = cmp.Or(update.Milestone, old.Milestone)
	v.Reference = cmp.Or(update.Reference, old.Reference)
	v.Start = cmp.Or(update.Start, old.Start)
	v.End = cmp.Or(update.End, old.End)
	v.Currency = cmp.Or(update.Currency, old.Currency)
	v.Total = cmp.Or(update.Total, old.Total)
	v.Paid = cmp.Or(update.Paid, old.Paid)
	v.Refunded = cmp.Or(update.Refunded, old.Refunded)
	v.Deadlines = slices.Clone(old.Deadlines)
	v.Facts = slices.Clone(old.Facts)
	if update.State == "noted" || old.State == "paid" && update.State == "invoiced" || old.State == "cancelled" && update.State == "refunded" {
		v.State = old.State
	}
	var question string
	for _, f := range update.Facts {
		n := slices.IndexFunc(v.Facts, func(a agenttools.RecordFact) bool { return strings.EqualFold(a.Label, f.Label) })
		if n == -1 {
			v.Facts = append(v.Facts, f)
		} else {
			if v.Facts[n].Value != f.Value {
				question = "The " + f.Label + " changed. Which version should I keep?"
			}
			v.Facts[n] = f
		}
	}
	for _, d := range update.Deadlines {
		n := slices.IndexFunc(v.Deadlines, func(a agenttools.Deadline) bool { return strings.EqualFold(a.Kind, d.Kind) })
		if n == -1 {
			v.Deadlines = append(v.Deadlines, d)
		} else {
			d.Kind = v.Deadlines[n].Kind
			d.Lead = cmp.Or(d.Lead, v.Deadlines[n].Lead)
			if d.When != v.Deadlines[n].When {
				question = "This deadline differs from the saved date. Use the new date?"
			}
			v.Deadlines[n] = d
		}
	}
	if old.Total != "" && update.Total != "" && scaled(old.Total) != scaled(update.Total) {
		question = fmt.Sprintf("The total changed from %s %s to %s %s. Is the new amount correct?", old.Currency, old.Total, v.Currency, v.Total)
	}
	for _, pair := range [][2]string{{old.Start, update.Start}, {old.End, update.End}} {
		if pair[0] != "" && pair[1] != "" && pair[0] != pair[1] {
			question = "This says " + pair[1] + ", but the current plan says " + pair[0] + ". Use the new date?"
		}
	}
	if update.Correction && (update.Previous != "" || old.Reference != "" && strings.EqualFold(update.Reference, old.Reference)) {
		question = ""
	}
	if scaled(v.Paid) < scaled(old.Paid) || scaled(v.Refunded) < scaled(old.Refunded) {
		question = "A cumulative payment or refund decreased. Is this a correction?"
	}
	if old.State == "cancelled" && v.State != "cancelled" {
		question = "This item was cancelled. Does this evidence reinstate it?"
	}
	if old.Reference == "" && update.Previous == "" && !sameRecord(old, v) {
		question = "There’s no shared reference. Do both records describe the same item?"
	}
	if !strings.EqualFold(old.Title, v.Title) && update.Previous == "" {
		question = "This reference appears under another name. Is this the same item?"
	}
	return v, question
}

func scaled(amount string) int64 {
	n, _ := agenttools.Measured(amount)
	return n
}

func sameRecord(a, b agenttools.Record) bool {
	return a.Title != "" && strings.EqualFold(a.Title, b.Title) && a.State == b.State && strings.EqualFold(a.Reference, b.Reference) && a.Currency == b.Currency &&
		(a.Total == "") == (b.Total == "") && scaled(a.Total) == scaled(b.Total) && scaled(a.Paid) == scaled(b.Paid) && scaled(a.Refunded) == scaled(b.Refunded) &&
		a.Start == b.Start && a.End == b.End && a.Milestone == b.Milestone && slices.Equal(a.Facts, b.Facts) && slices.Equal(a.Deadlines, b.Deadlines)
}

func readableDay(s string) string {
	if t, ok := agenttools.RecordTime(s, time.UTC); ok && len(s) == 10 {
		return t.Format("2 January 2006")
	}
	return s
}
