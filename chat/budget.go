package chat

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type Expense struct {
	Payment         *Payment `json:"payment,omitempty"`
	ChargedFor      int      `json:"chargedFor,omitzero"`
	agenttools.Cost `json:",inline"`
	ID              string `json:"id"`
	Board           string `json:"boardId,omitempty"`
	Option          string `json:"optionId,omitempty"`
	Total           string `json:"total,omitempty"`
}

type Budget struct {
	Start  string      `json:"start,omitempty"`
	End    string      `json:"end,omitempty"`
	Rev    int64       `json:"rev"`
	People int         `json:"people"`
	Items  []Expense   `json:"items"`
	Totals []CostTotal `json:"totals,omitempty"`
}

type CostTotal struct {
	Currency  string `json:"currency"`
	Estimated string `json:"estimated"`
	Selected  string `json:"selected"`
	Committed string `json:"committed"`
	Actual    string `json:"actual"`
	Forecast  string `json:"forecast"`
	PerPerson string `json:"perPerson"`
	Ceiling   string `json:"ceiling,omitempty"`
	Remaining string `json:"remaining,omitempty"`
}

type CostEdit struct {
	ID     string           `json:"id,omitempty"`
	People int              `json:"people,omitzero"`
	Cost   *agenttools.Cost `json:"cost,omitempty"`
}

func money(n *big.Int) string {
	// Amounts already represent ten-thousandths. Format the digits directly
	// to preserve arbitrary precision without reducing a fraction.
	digits := n.String()
	sign := ""
	if n.Sign() < 0 {
		sign, digits = "-", digits[1:]
	}
	if len(digits) < 5 {
		digits = "00000"[len(digits):] + digits
	}
	point := len(digits) - 4
	fraction := strings.TrimRight(digits[point:], "0")
	if fraction == "" {
		return sign + digits[:point]
	}
	return sign + digits[:point] + "." + fraction
}

// Individual prices use the monitor's four-place fixed-point grammar.
// Quantities, party size and sums can exceed int64. Only the displayed
// per-person estimate is rounded. No currencies are ever converted.
func costValue(c agenttools.Cost, people int) *big.Int {
	return c.Value(people)
}

type amounts struct{ estimated, selected, committed, actual, sum big.Int }

func (e Expense) value(people int) *big.Int {
	// Changing the forecast party never changes an existing bill.
	if e.ChargedFor > 0 && e.fixed() {
		people = e.ChargedFor
	}
	return costValue(e.Cost, people)
}

func (b Budget) amounts() map[string]*amounts {
	by := make(map[string]*amounts)
	for _, line := range b.Items {
		a := by[line.Currency]
		if a == nil {
			a = &amounts{}
			by[line.Currency] = a
		}
		var part *big.Int
		switch line.Stage {
		case "estimated":
			part = &a.estimated
		case "selected":
			part = &a.selected
		case "committed":
			part = &a.committed
		case "actual":
			part = &a.actual
		default:
			continue
		}
		n := line.value(b.People)
		if p := line.Payment; p != nil && line.Stage == "committed" {
			paid := big.NewInt(scaled(p.Paid) - scaled(p.Refunded))
			a.actual.Add(&a.actual, paid)
			a.committed.Add(&a.committed, big.NewInt(scaled(p.Outstanding)))
		} else {
			part.Add(part, n)
		}
		a.sum.Add(&a.sum, n)
	}
	return by
}

func (b *Budget) summarize(l *ProjectLimits) {
	if b.People == 0 {
		return
	}
	b.Totals = nil
	by := b.amounts()
	var cap *big.Int
	if l != nil && l.Budget != "" && (l.Basis == "person" || l.Basis == "total") {
		cap = costValue(agenttools.Cost{Amount: l.Budget, Quantity: 1, Scope: l.Basis}, b.People)
		if by[l.Currency] == nil {
			by[l.Currency] = &amounts{}
		}
	}
	for currency, a := range by {
		share := new(big.Rat).SetFrac(&a.sum, big.NewInt(int64(b.People)*10000)).FloatString(4)
		row := CostTotal{Currency: currency, Estimated: money(&a.estimated), Selected: money(&a.selected), Committed: money(&a.committed),
			Actual: money(&a.actual), Forecast: money(&a.sum), PerPerson: strings.TrimRight(strings.TrimRight(share, "0"), ".")}
		if cap != nil && l.Currency == currency {
			row.Ceiling = money(cap)
			row.Remaining = money(new(big.Int).Sub(cap, &a.sum))
		}
		b.Totals = append(b.Totals, row)
	}
	slices.SortFunc(b.Totals, func(a, c CostTotal) int { return strings.Compare(a.Currency, c.Currency) })
	for i, item := range b.Items {
		b.Items[i].Total = money(item.value(b.People))
	}
}

func loadBudget(ctx context.Context, tx pgx.Tx, topic string) (Budget, error) {
	var b Budget
	err := tx.QueryRow(ctx, `SELECT cost_plan FROM topics WHERE id=$1 AND in_workspace AND codex_visible AND state='active'`, topic).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrWorkChanged
	}
	return b, err
}

func saveBudget(ctx context.Context, tx pgx.Tx, topic string, b Budget) error {
	if err := reviewAfterChange(ctx, tx, topic); err != nil {
		return err
	}
	if err := cancelChecks(ctx, tx, topic, ""); err != nil {
		return err
	}
	before := b.Rev
	b.Rev++
	b.Totals = nil
	for i := range b.Items {
		b.Items[i].Total = ""
	}
	tag, err := tx.Exec(ctx, `UPDATE topics SET cost_plan=$2 WHERE id=$1 AND in_workspace AND state='active'
 AND (cost_plan->>'rev')::bigint=$3`, topic, b, before)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

func (b *Budget) put(id string, c agenttools.Cost, fromOwnerText bool) error {
	if !c.Valid() {
		return ErrWorkInvalid
	}
	match := -1
	for i, e := range b.Items {
		if id != "" && id == e.ID {
			match = i
		}
		if strings.EqualFold(e.Title, c.Title) {
			if fromOwnerText {
				match = i
			} else if id != e.ID {
				return ErrWorkChanged
			}
		}
	}
	if match < 0 {
		if id != "" {
			return ErrWorkChanged
		}
		b.Items = append(b.Items, Expense{ID: newID()})
		match = len(b.Items) - 1
	}
	line := &b.Items[match]
	if fromOwnerText && (line.Stage == "actual" && c.Stage != "actual" || line.Stage == "committed" && c.Stage != "actual" && c.Stage != "committed") {
		return ErrWorkChanged
	}
	if fromOwnerText && line.Payment != nil {
		return ErrWorkChanged
	}
	line.Payment = nil
	line.Cost = c
	if line.Scope == "person" && line.fixed() {
		if line.ChargedFor == 0 {
			line.ChargedFor = b.People
		}
	} else {
		line.ChargedFor = 0
	}
	return nil
}

func (c WorkChange) projectEdit() bool {
	return !c.fromProposal && c.Target != "" && c.Rev > 0 && c.Answer == "" && c.At == "" && c.Cooldown == "" && c.Status == "" && c.Title == ""
}

func (c WorkChange) editCost(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() || c.Expense == nil {
		return ErrWorkInvalid
	}
	x := *c.Expense
	b, err := loadBudget(ctx, tx, c.Target)
	if err != nil {
		return err
	}
	if c.Rev != b.Rev {
		return ErrWorkChanged
	}
	switch c.Action {
	case "set_people":
		if x.People < 1 || x.People > 10000 || x.Cost != nil || x.ID != "" {
			return ErrWorkInvalid
		}
		b.People = x.People
	case "save_cost":
		if x.People != 0 || x.Cost == nil {
			return ErrWorkInvalid
		}
		if err = b.put(x.ID, *x.Cost, false); err != nil {
			return err
		}
	case "remove_cost":
		if x.People != 0 || x.Cost != nil || x.ID == "" {
			return ErrWorkInvalid
		}
		i := slices.IndexFunc(b.Items, func(v Expense) bool { return v.ID == x.ID })
		if i < 0 {
			return ErrWorkChanged
		}
		b.Items = slices.Delete(b.Items, i, i+1)
	default:
		return ErrWorkInvalid
	}
	return saveBudget(ctx, tx, c.Target, b)
}

// Existing topics must be visible in the claim. A newly created topic
// can be addressed only by its single, implicit link in this reply.
func (j *Job) costProject(target, linked string) (string, int64, error) {
	topic := target
	if topic == "" {
		topic = linked
	}
	if !j.main && topic != j.topic || j.main && topic == j.topic {
		return "", 0, ErrWorkInvalid
	}
	expected := j.costVersions[topic]
	if expected == 0 {
		if target != "" || !slices.ContainsFunc(j.proposals, func(a agenttools.Proposal) bool { return a.Tool == "create_topic" }) {
			return "", 0, ErrWorkInvalid
		}
		expected = 1
	}

	return topic, expected, nil
}

func (j *Job) recordCosts(ctx context.Context, tx pgx.Tx, message, linked string) error {
	for _, p := range j.proposals {
		if p.Tool != "record_costs" {
			continue
		}
		if !j.interactive || j.task != "" || j.callback != "" || j.scheduled || j.event || currentOnly(j.owner) || p.Budget == nil || !strings.Contains(j.owner, p.Detail) || !p.Budget.StatedIn(j.owner) {
			return ErrWorkInvalid
		}
		topic, expected, err := j.costProject(p.Target, linked)
		if err != nil {
			return err
		}
		b, err := loadBudget(ctx, tx, topic)
		if err != nil {
			return err
		}
		if b.Rev != expected {
			return errNewInput
		}
		if p.Budget.People > 0 {
			b.People = p.Budget.People
		}
		for _, line := range p.Budget.Costs {
			if err = b.put("", line, true); err != nil {
				return err
			}
		}
		if err = saveBudget(ctx, tx, topic, b); err != nil {
			return err
		}
		j.costVersions[topic] = b.Rev + 1
		if j.main {
			return linkTopic(ctx, tx, message, topic)
		}
	}
	return nil
}
