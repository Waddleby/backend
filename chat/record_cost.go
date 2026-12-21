package chat

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Payment separates evidence of settlement from the projected obligation.
// A partial payment moves that portion from committed to actual exactly once.
type Payment struct {
	Record      string `json:"recordId"`
	Total       string `json:"total,omitempty"`
	Paid        string `json:"paid"`
	Refunded    string `json:"refunded"`
	Outstanding string `json:"outstanding"`
}

func paymentFor(r agenttools.Record, id string) *Payment {
	if r.Currency == "" || r.State == "noted" || r.State == "cancelled" && r.Paid == "" {
		return nil
	}
	due := max(0, scaled(r.Total)-scaled(r.Paid))
	if r.State == "cancelled" {
		due = 0
	}
	return &Payment{Record: id, Total: r.Total, Paid: cmp.Or(r.Paid, "0"), Refunded: cmp.Or(r.Refunded, "0"), Outstanding: money(big.NewInt(due))}
}

func (p Payment) forecast() int64 { return scaled(p.Paid) - scaled(p.Refunded) + scaled(p.Outstanding) }

type recordCost struct {
	Before *Expense `json:"before,omitempty"`
	After  *Expense `json:"after,omitempty"`
}

// Match by stable record or explicit estimate ID. A best guess about a
// similarly named bill is never enough to overwrite an unrelated payment.
func (c *recordChange) costPlan(ctx context.Context, tx pgx.Tx, old recordChange, confirm bool) (Budget, error) {
	var b Budget
	p := paymentFor(c.Resolved, c.ID)
	prev := old.Effects.Cost
	if p == nil && (prev == nil || prev.After == nil) {
		return b, nil
	}
	b, err := loadBudget(ctx, tx, c.Topic)
	if err != nil {
		return b, err
	}
	if c.Effects.BudgetRev > 0 && b.Rev != c.Effects.BudgetRev {
		if confirm {
			return b, ErrWorkChanged
		}
		c.Question = cmp.Or(c.Question, "Your budget changed. Check the new amount before applying.")
	}
	c.Effects.BudgetRev = b.Rev
	target := c.Reading.Expense
	if prev != nil && prev.After != nil {
		target = prev.After.ID
	}
	// Replacing a named estimate is safe even if its original unit differs.
	pos := slices.IndexFunc(b.Items, func(e Expense) bool {
		if target != "" {
			return e.ID == target
		}
		return strings.EqualFold(e.Title, c.Resolved.Title)
	})
	var change recordCost
	title := c.Resolved.Title
	var line Expense
	if pos >= 0 {
		line = b.Items[pos]
		before := line
		change.Before = &before
		title = line.Title
		if line.Payment != nil && line.Payment.Record != old.ID {
			// Same merchant, different reservations. Keep both with unique names.
			pos = -1
			change.Before = nil
			title = c.distinctTitle(b)
		} else if !confirm && (line.Currency != c.Resolved.Currency || line.fixed() && line.Payment == nil) {
			c.Question = cmp.Or(c.Question, "This would replace an existing bill or change its currency. Use the new amount?")
		}
	} else if target != "" {
		if !confirm {
			c.Question = cmp.Or(c.Question, "The matching cost was removed. Add this as a new expense?")
		}
		title = c.distinctTitle(b)
	}
	if p == nil {
		// Cancellation without any recorded payment releases the obligation.
		if pos < 0 {
			return b, nil
		}
		b.Items = slices.Delete(b.Items, pos, pos+1)
		label := "Removed the uncharged expense “" + title + "”."
		if c.Question != "" && !confirm {
			label = "Remove the uncharged expense “" + title + "”."
		}
		c.Effects.Changes = append(c.Effects.Changes, label)
	} else {
		if pos < 0 {
			line = Expense{ID: newID()}
		}
		stage := "committed"
		if scaled(p.Outstanding) == 0 {
			stage = "actual"
		}
		line.Cost = agenttools.Cost{Title: title, Quantity: 1, Scope: "shared", Currency: c.Resolved.Currency, Stage: stage, Amount: money(big.NewInt(p.forecast()))}
		if !line.Valid() {
			return b, ErrWorkInvalid
		}
		line.Payment = p
		line.ChargedFor = 0
		change.After = &line
		if pos < 0 {
			b.Items = append(b.Items, line)
		} else {
			b.Items[pos] = line
		}
		impact := fmt.Sprintf("Recorded %s %s for %s.", line.Currency, line.Amount, title)
		if before := change.Before; before != nil {
			delta := new(big.Int).Sub(line.value(b.People), before.value(b.People))
			impact = fmt.Sprintf("%s changed from %s %s to %s %s.", title, before.Currency, money(before.value(b.People)), line.Currency, line.Amount)
			if before.Currency == line.Currency && delta.Sign() != 0 {
				direction := "less"
				if delta.Sign() > 0 {
					direction = "more"
				}
				impact += fmt.Sprintf(" That’s %s %s %s.", line.Currency, money(delta.Abs(delta)), direction)
			}
		}
		if c.Question != "" && !confirm {
			impact = fmt.Sprintf("New expense · %s %s", line.Currency, line.Amount)
			if before := change.Before; before != nil {
				impact = fmt.Sprintf("%s · %s %s → %s %s", title, before.Currency, money(before.value(b.People)), line.Currency, line.Amount)
			}
		}
		c.Effects.Changes = append(c.Effects.Changes, impact)
	}
	c.Effects.Cost = &change
	return b, nil
}

func (c recordChange) distinctTitle(b Budget) string {
	title := c.Resolved.Title
	for i := 2; slices.ContainsFunc(b.Items, func(a Expense) bool { return strings.EqualFold(a.Title, title) }); i++ {
		title = fmt.Sprintf("%.86s (%d)", c.Resolved.Title, i)
	}
	return title
}
