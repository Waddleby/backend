package chat

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Recommendations carry no execution authority. Recompute from published
// facts on the same snapshot as For You, including any dismissal.
type Opportunity struct {
	saving       int64
	urgent       bool
	dismissed    int
	importance   int
	Impact       *Impact    `json:"impact,omitempty"`
	Alternatives []string   `json:"alternatives,omitempty"`
	Basis        string     `json:"reason,omitempty"`
	Observed     *time.Time `json:"observed,omitempty"`
	ID           string     `json:"id"`
	Topic        string     `json:"topicId"`
	Kind         string     `json:"kind"`
	Rev          int64      `json:"rev"`
	Title        string     `json:"title"`
	Detail       string     `json:"detail"`
	Evidence     string     `json:"evidence"`
	Source       string     `json:"source"`
	Related      string     `json:"relatedTopic,omitempty"`
	option, key  string
}

const availableEvidence = `(SELECT jsonb_object_agg(coalesce(b.id,e.id)::text,coalesce(d.fingerprint,''))
 FROM opportunity_sources e LEFT JOIN shortlists b ON b.message_id=e.message_id
 LEFT JOIN opportunity_dismissals d ON d.source_id=coalesce(b.id,e.schedule_id))`

func amount(n int64) string {
	if n%10000 == 0 {
		return fmt.Sprint(n / 10000)
	}
	return strings.TrimRight(fmt.Sprintf("%d.%04d", n/10000, n%10000), "0")
}

func signature(values ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(values, "\x00"))))
}

func (w *Workspace) recommendations(evidence map[string]string) {
	if w.Paused || w.Initiative == "Quiet" {
		return
	}
	topics := make(map[string]WorkTopic)
	for _, topic := range w.Topics {
		if !topic.Archived {
			topics[topic.ID] = topic
		}
	}
	for _, b := range w.Shortlists {
		dismissed, current := evidence[b.ID]
		topic, active := topics[b.Topic]
		if !current || !active || b.Changed {
			continue
		}
		var limits ProjectLimits
		if topic.Limits != nil {
			limits = *topic.Limits
		}
		quotes := priceDrops(b, limits)
		var o Opportunity
		ok := len(quotes) > 0
		if ok {
			o = quotes[0]
			if len(quotes) > 1 {
				g := tradeoffGroup(quotes, limits)
				// Revalidate even the selected quote when a price or dismissal changes.
				if dismissed == g.key {
					continue
				}
				w.tradeoffs = append(w.tradeoffs, g)
				if raw := w.assessments[g.key]; raw != "" {
					ranked := g.selectRows(raw)
					if len(ranked) == 0 {
						continue
					}
					o = ranked[0]
				}
				o.key = g.key
			}
		}
		if !ok {
			o, ok = keepDates(b, limits)
		}
		if !ok {
			o, ok = availableAgain(b, limits)
		}
		if !ok || o.key == dismissed {
			continue
		}
		for _, v := range b.Options {
			if v.ID == o.option {
				if !v.Observed.IsZero() {
					o.Observed = &v.Observed
				}
				if v.Impact != nil && v.Impact.Direction == "less" && !v.Impact.Blocked {
					o.Impact = v.Impact
				}
			} else if v.Current && v.State != "dismissed" && v.Report.Availability != "unavailable" && optionFit(limits.Constraints, b.Category, b.Basis, v.Report) == "" {
				o.Alternatives = append(o.Alternatives, v.Report.Name)
			}
		}
		w.checkRelated(&o, topics, b)
		w.Opportunities = append(w.Opportunities, o)
	}
	for _, m := range w.Monitors {
		if len(m.History) == 0 {
			continue
		}
		dismissed, current := evidence[m.History[0].ID]
		if !current {
			continue
		}
		if o, ok := monitorChange(m); ok && dismissed != o.key {
			o.Observed = &m.History[0].At
			o.Basis = "Owner target reached"
			w.Opportunities = append(w.Opportunities, o)
		}
	}
	// A missing cost can reverse a decision. Surface an alternative only
	// once its published quote still leaves a verifiable net saving.
	for _, plan := range w.Scenarios {
		if _, ok := topics[plan.Topic]; !ok {
			continue
		}
		if o, ok := scenarioOpportunity(plan); ok && o.key != evidence[plan.ID] {
			w.Opportunities = append(w.Opportunities, o)
		}
	}
	// Put requested thresholds first. Never compare dollar savings
	// across incompatible currencies, dates or party sizes.
	slices.SortStableFunc(w.Opportunities, func(a, b Opportunity) int {
		if (a.Kind == "monitor") != (b.Kind == "monitor") {
			if a.Kind == "monitor" {
				return -1
			}
			return 1
		}
		if a.Observed != nil && b.Observed != nil {
			return b.Observed.Compare(*a.Observed)
		}
		if a.Observed != nil {
			return -1
		}
		if b.Observed != nil {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// The same listing must actually transition from unavailable to available.
// An empty search, changed stay or a new seller cannot establish this.
func availableAgain(b Shortlist, l ProjectLimits) (Opportunity, bool) {
	if b.Changed || l.Required != "" || !slices.Contains([]string{"flight", "stay", "product"}, b.Category) {
		return Opportunity{}, false
	}
	for _, v := range b.Options {
		q := v.Report
		if !v.Current || v.State != "open" || len(v.History) == 0 || q.Availability != "available" || q.Source == "" || optionFit(l.Constraints, b.Category, b.Basis, q) != "" {
			continue
		}
		old := v.History[0]
		if old.Availability != "unavailable" || old.Source != q.Source || old.Start != q.Start || old.End != q.End || !old.Observed.Before(v.Observed) {
			continue
		}
		if b.Category != "product" && (q.Start == "" || q.Start < v.Observed.Format(time.DateOnly) || b.Category == "stay" && q.End <= q.Start) {
			continue
		}
		return Opportunity{ID: b.ID, Topic: b.Topic, Rev: b.Rev, Kind: "shortlist", Title: q.Name + " is available again",
			Basis: "Availability changed", Detail: "The previous check found no availability at this listing. Confirm current terms before choosing.",
			Evidence: q.Tradeoff, Source: q.Source, option: v.ID, key: signature("available", v.ID, q.Start, q.End, q.Source, old.Observed.UTC().Format(time.RFC3339))}, true
	}
	return Opportunity{}, false
}

// Only make the counter-recommendation when the ticket saving and
// increased lodging estimate come from the same projected budget.
func keepDates(b Shortlist, l ProjectLimits) (Opportunity, bool) {
	if b.Category != "flight" || b.Changed {
		return Opportunity{}, false
	}
	for _, v := range b.Options {
		q := v.Report
		if v.State != "open" || !v.Current || v.Impact == nil || v.Impact.Direction != "more" || q.Availability != "available" || q.Source == "" || optionFit(l.Constraints, b.Category, b.Basis, q) != "" {
			continue
		}
		if !slices.ContainsFunc(b.Options, func(c Choice) bool {
			return c.State == "selected" && c.Current && comparableOffers(q, c.Report, b.Category) && c.Report.Start != q.Start
		}) {
			continue
		}
		var flight, room, total string
		for _, part := range v.Impact.Lines {
			if part.Currency != q.Currency {
				continue
			}
			if part.Title == b.Title && strings.HasPrefix(part.Delta, "-") {
				flight = part.Delta[1:]
			}
			if part.Title != b.Title && !strings.HasPrefix(part.Delta, "-") {
				room = part.Delta
			}
		}
		for _, row := range v.Impact.Currencies {
			if row.Currency == q.Currency {
				total = row.Delta
			}
		}
		if len(v.Impact.Lines) != 2 || flight == "" || room == "" || total == "" {
			continue
		}
		return Opportunity{ID: b.ID, Kind: "shortlist", Topic: b.Topic, Rev: b.Rev, Source: q.Source, Evidence: q.Tradeoff,
			Title:  "Keep the current dates to save an estimated " + q.Currency + " " + total,
			Detail: "The flight saves " + q.Currency + " " + flight + " across the group. Extra lodging adds about " + q.Currency + " " + room + " at the previous rate. Check current availability and change fees.",
			option: v.ID, key: signature(v.ID, q.Start, q.End, q.Currency, flight, room)}, true
	}
	return Opportunity{}, false
}

func comparableOffers(a, b agenttools.Option, category string) bool {
	if a.Currency == "" || a.Currency != b.Currency || a.Availability != "available" || b.Availability != "available" || a.Source == "" || b.Source == "" {
		return false
	}
	switch category {
	case "flight":
		return a.Start != "" && b.Start != "" && (a.End == "") == (b.End == "")
	case "stay":
		return a.Start != "" && a.End > a.Start && a.Start == b.Start && a.End == b.End
	case "product":
		return true
	}
	return false
}

// A choice must beat the actual selection, or (without a selection) its
// own prior offer. Never compare two unrelated latest observations.
func savings(b Shortlist, l ProjectLimits) (Opportunity, bool) {
	drops := priceDrops(b, l)
	if len(drops) == 0 {
		return Opportunity{}, false
	}
	return drops[0], true
}

func priceDrops(b Shortlist, l ProjectLimits) []Opportunity {
	var result []Opportunity
	basis := map[string]string{"total": " total", "person": " per person", "night": " per night", "item": " each", "month": " per month", "year": " per year"}[b.Basis]
	if b.Changed || basis == "" || l.Required != "" {
		return nil
	}
	var chosen *Choice
	for i, v := range b.Options {
		if v.State == "selected" {
			chosen = &b.Options[i]
		}
	}
	var currency string
	for _, v := range b.Options {
		q := v.Report
		if !v.Current || v.State != "open" || optionFit(l.Constraints, b.Category, b.Basis, q) != "" {
			continue
		}
		// A cheaper ticket may require another night, or a recorded
		// payment may prevent this switch. Never advertise a net saving then.
		if chosen != nil && v.Impact != nil && v.Impact.Direction != "less" {
			continue
		}
		base := q
		why := "since the previous check"
		if chosen != nil {
			if !chosen.Current {
				continue
			}
			base = chosen.Report
			why = "compared with " + base.Name
		} else {
			if len(v.History) == 0 {
				continue
			}
			h := v.History[0]
			base.Price, base.Currency, base.Availability, base.Start, base.End, base.Source = h.Price, h.Currency, h.Availability, h.Start, h.End, h.Source
		}
		if !comparableOffers(q, base, b.Category) {
			continue
		}
		before, a := agenttools.Measured(base.Price)
		price, z := agenttools.Measured(q.Price)
		if !a || !z || price >= before {
			continue
		}
		if chosen == nil && (q.Start != base.Start || q.End != base.End) {
			continue
		}
		diff := before - price
		if currency != "" && currency != q.Currency {
			continue
		}
		currency = q.Currency
		detail := fmt.Sprintf("%s %s → %s %s%s %s.", q.Currency, amount(before), q.Currency, amount(price), basis, why)
		if b.Category == "stay" && b.Basis == "night" {
			nights := daysBetween(q.Start, q.End)
			if nights > 1 && nights <= 366 {
				detail += fmt.Sprintf(" That’s %s %s over %d nights.", q.Currency, amount(diff*int64(nights)), nights)
			}
		}
		if b.Category == "flight" && (base.Start != q.Start || base.End != q.End) {
			if n := daysBetween(base.Start, q.Start); n != 0 {
				direction := "later"
				if n < 0 {
					direction = "earlier"
					n = -n
				}
				unit := "days"
				if n == 1 {
					unit = "day"
				}
				detail += fmt.Sprintf(" Leaves %d %s %s on %s.", n, unit, direction, q.Start)
			}
			if base.End != q.End {
				detail += " Returns on " + q.End + "."
			}
			detail += " Check lodging and change fees before switching. Savings cover the fare only."
		}
		stamp := signature(v.ID, base.Name, q.Currency, amount(before), amount(price), q.Start, q.End, base.Start, base.End)
		result = append(result, Opportunity{saving: diff, ID: b.ID, Rev: b.Rev, Topic: b.Topic, Kind: "shortlist", Basis: "Comparable price drop",
			Title:  fmt.Sprintf("%s could save %s %s%s", q.Name, q.Currency, amount(diff), basis),
			Detail: detail, Evidence: q.Tradeoff, Source: q.Source, option: v.ID, key: stamp})
	}
	// A purely numerical comparison until the private assessment arrives.
	slices.SortStableFunc(result, func(a, b Opportunity) int { return cmp.Compare(b.saving, a.saving) })
	return result
}

func scenarioOpportunity(plan ProjectScenario) (Opportunity, bool) {
	q := plan.Quote
	impact := plan.Impact
	if plan.Changed || q == nil || q.Status != "verified" || q.Source == "" || q.Checked == nil || plan.Plan.Missing == nil || impact.Blocked || impact.Direction != "less" || len(impact.Currencies) != 1 {
		return Opportunity{}, false
	}
	delta := impact.Currencies[0]
	if !strings.HasPrefix(delta.Delta, "-") || delta.Currency != plan.Plan.Missing.Currency {
		return Opportunity{}, false
	}
	return Opportunity{ID: plan.ID, Rev: plan.Rev, Topic: plan.Topic, Kind: "scenario", Basis: "Verified missing cost", Observed: q.Checked,
		Title:    plan.Plan.Title + " could save " + delta.Currency + " " + strings.TrimPrefix(delta.Delta, "-"),
		Detail:   fmt.Sprintf("Including %s, the forecast changes from %s to %s %s. Review the trade-offs before switching.", plan.Plan.Missing.Title, delta.Before, delta.After, delta.Currency),
		Evidence: q.Summary, Source: q.Source, Impact: &impact, key: signature(plan.ID, fmt.Sprint(plan.Rev), delta.Currency, delta.Before, delta.After, q.Source)}, true
}

func daysBetween(start, end string) int {
	a, err := time.Parse(time.DateOnly, start)
	b, err2 := time.Parse(time.DateOnly, end)
	if err != nil || err2 != nil {
		return 0
	}
	return int((b.Unix() - a.Unix()) / 86400)
}

// Only an owner-defined project link may join two sets of dates. Keep
// the resulting note out of public searches and other topics' prompts.
func (w *Workspace) checkRelated(o *Opportunity, topics map[string]WorkTopic, b Shortlist) {
	if b.Category != "flight" && b.Category != "stay" {
		return
	}
	for _, x := range w.Links {
		if x.Inactive || x.Topic != b.Topic || x.Kind != "project" || x.Source != "" {
			continue
		}
		for _, y := range w.Links {
			other, active := topics[y.Topic]
			if !active || x.Topic == y.Topic || y.Inactive || y.Kind != "project" || y.Source != "" || !strings.EqualFold(x.Reference, y.Reference) || other.Limits == nil || other.Limits.Start == "" {
				continue
			}
			for _, v := range b.Options {
				if v.ID != o.option || v.Report.End == "" {
					continue
				}
				o.Related = other.ID
				if optionFit(other.Limits.Constraints, b.Category, b.Basis, v.Report) == "dates" {
					o.Detail += " The dates fall outside the window for " + other.Title + "."
				} else {
					o.Detail += " The dates also fit " + other.Title + "."
				}
				return
			}
		}
	}
}

func monitorChange(m WebMonitor) (Opportunity, bool) {
	if len(m.History) < 2 || m.Status != "active" && m.Status != "met" || m.Compare != "below" && m.Compare != "at_most" {
		return Opportunity{}, false
	}
	a, b := m.History[0], m.History[1]
	latest, ok := agenttools.Measured(a.Value)
	prev, valid := agenttools.Measured(b.Value)
	if !a.Matched || !ok || !valid || prev <= latest || a.Source == "" || b.Source == "" || m.Value != a.Value {
		return Opportunity{}, false
	}
	return Opportunity{ID: m.ID, Topic: m.Topic, Rev: m.Rev, Kind: "monitor", Title: m.Title + " dropped by " + m.Unit + " " + amount(prev-latest),
		Detail:   fmt.Sprintf("%s %s → %s %s. This meets your target of %s %s.", m.Unit, b.Value, m.Unit, a.Value, m.Unit, m.Threshold),
		Evidence: a.Summary, Source: a.Source, key: signature(m.ID, m.Unit, amount(latest), m.Threshold)}, true
}

func (c WorkChange) dismissOpportunity(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Rev <= 0 || c.Target == "" || c.Answer != "" || c.Title != "" || c.At != "" || c.Status != "" || c.Cooldown != "" {
		return ErrWorkInvalid
	}
	w, err := readWorkspace(ctx, tx)
	if err != nil {
		return err
	}
	for _, o := range w.Opportunities {
		if c.Target == o.ID && c.Rev == o.Rev {
			_, err = tx.Exec(ctx, `INSERT INTO opportunity_dismissals(source_id,fingerprint) VALUES($1,$2)
    ON CONFLICT(source_id) DO UPDATE SET fingerprint=excluded.fingerprint,dismissed_at=now()`, o.ID, o.key)
			return err
		}
	}
	return ErrWorkChanged
}
