package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
)

// Options are the owner's switches for work in the background. Every process
// follows them without a restart.
type Options struct {
	ScheduledAI     bool `json:"scheduledAI"`
	ConnectorChecks bool `json:"connectorChecks"`
	// Timing is the learned notification threshold: observe, adaptive or off.
	Timing string `json:"timing"`
	// Screening says what the quick check may do: local, shadow or filter.
	Screening     string  `json:"screening"`
	Confidence    float64 `json:"confidence"`
	MonthlyTokens int     `json:"monthlyTokens"`
	SelfHosted    bool    `json:"selfHosted"`
}

func (o Options) valid() bool {
	return (o.Timing == "observe" || o.Timing == "adaptive" || o.Timing == "off") &&
		(o.Screening == "local" || o.Screening == "shadow" || o.Screening == "filter") &&
		o.Confidence > 0 && o.Confidence <= 1 && o.MonthlyTokens >= 0 && o.MonthlyTokens <= 1_000_000_000
}

// runsAI and checksApps are off switches, never quotas.
func (p SchedulePolicy) runsAI() bool {
	if o := p.chosen(); o != nil {
		return o.ScheduledAI
	}
	return p.scheduledAI
}

func (p SchedulePolicy) checksApps() bool {
	if o := p.chosen(); o != nil {
		return o.ConnectorChecks
	}
	return p.connectorChecks
}

func (p SchedulePolicy) chosen() *Options {
	if p.options == nil {
		return nil
	}
	return p.options.Load()
}

// screening returns the configuration with the owner's choice. It stays empty in
// a process that screens nothing.
func (s *Store) screening() TriageConfig {
	c := s.triage
	if o := s.schedule.chosen(); o != nil && c.Mode != "" {
		c.Timing, c.Mode, c.Confidence, c.MonthlyTokens, c.SelfHosted = o.Timing, o.Screening, o.Confidence, o.MonthlyTokens, o.SelfHosted
	}
	return c
}

// TakeOptions makes the worker's variables the owner's choice, once.
func (s *Store) TakeOptions(ctx context.Context) error {
	c := s.triage
	first := Options{ScheduledAI: s.schedule.scheduledAI, ConnectorChecks: s.schedule.connectorChecks, Timing: c.Timing,
		Screening: c.Mode, Confidence: c.Confidence, MonthlyTokens: c.MonthlyTokens, SelfHosted: c.SelfHosted}
	if !first.valid() {
		return errors.New("invalid background settings")
	}
	data, err := json.Marshal(first)
	if err != nil {
		return err
	}
	tag, err := s.db.Exec(ctx, "INSERT INTO server_options(options) VALUES($1) ON CONFLICT DO NOTHING", data)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var unused []string
		for _, name := range []string{"SCHEDULED_AI", "CONNECTOR_CHECKS", "UPDATE_TIMING", "TRIAGE_MODE", "TRIAGE_CONFIDENCE", "TRIAGE_MONTHLY_TOKENS", "TRIAGE_SELF_HOSTED"} {
			if os.Getenv("WADDLEBY_"+name) != "" {
				unused = append(unused, "WADDLEBY_"+name)
			}
		}
		if len(unused) > 0 {
			slog.Warn("these settings are on the web page now and no longer read, you can delete them", "settings", strings.Join(unused, ", "))
		}
	}
	return s.loadOptions(ctx)
}

func (s *Store) readOptions(ctx context.Context) (o Options, rev int64, err error) {
	var data []byte
	if err = s.db.QueryRow(ctx, "SELECT rev,options FROM server_options").Scan(&rev, &data); err == nil {
		err = json.Unmarshal(data, &o)
	}
	return o, rev, err
}

// loadOptions picks up a change made by any process.
func (s *Store) loadOptions(ctx context.Context) error {
	o, _, err := s.readOptions(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		s.schedule.options.Store(&o)
	}
	return err
}

const (
	workOptions      = "background"
	screeningOptions = "screening-rules"
)

// Setup offers these switches on the settings page.
func (s *Store) Setup() setup.Source { return optionForms{s} }

type optionForms struct{ store *Store }

func (f optionForms) Groups(ctx context.Context) ([]setup.Group, error) {
	o, rev, err := f.store.readOptions(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		// The worker saves the first ones when it starts.
		return nil, errors.New("background settings are not ready")
	}
	if err != nil {
		return nil, err
	}
	version := strconv.FormatInt(rev, 10)
	return []setup.Group{
		{ID: screeningOptions, Section: "models", Title: "What the quick check may do", Fixed: true, Rev: version, Guide: "settings-guide",
			Description: "Doors, windows, locks and alarms always reach Pip.",
			Fields: []connector.Field{
				{Key: "screening", Type: "select", Label: "Quick check", Required: true, Options: []connector.Option{
					{Value: "local", Label: "Off. Pip looks at every update"}, {Value: "shadow", Label: "Try it out. Only record its votes"}, {Value: "filter", Label: "On. Leave out what is clearly unimportant"}}},
				{Key: "confidence", Type: "number", Label: "How sure it has to be", Hint: "From 0 to 1. 0.99 leaves out the least.", Advanced: true},
				{Key: "selfHosted", Type: "toggle", Label: "No monthly limit", Hint: "For a model on your own server.", Advanced: true},
				{Key: "monthlyTokens", Type: "number", Label: "Tokens per month", Hint: "After that, Pip looks at every update again.", Advanced: true},
			},
			Entries: []setup.Entry{{ID: screeningOptions, Name: "Quick check", Values: settings.Values{"screening": o.Screening, "confidence": o.Confidence, "selfHosted": o.SelfHosted, "monthlyTokens": o.MonthlyTokens}}}},
		{ID: workOptions, Section: "background", Title: "Background work", Fixed: true, Rev: version, Guide: "settings-guide",
			Fields: []connector.Field{
				{Key: "scheduledAI", Type: "toggle", Label: "Scheduled work", Hint: "Follow-ups, recurring tasks, research and briefs."},
				{Key: "connectorChecks", Type: "toggle", Label: "Changes in connected apps", Hint: "Pip looks at new messages, events and other updates by itself."},
				{Key: "timing", Type: "select", Label: "Learn when to notify you", Required: true, Options: []connector.Option{
					{Value: "observe", Label: "Only compare, change nothing"}, {Value: "adaptive", Label: "On"}, {Value: "off", Label: "Off"}}},
			},
			Entries: []setup.Entry{{ID: workOptions, Name: "Background work", Values: settings.Values{"scheduledAI": o.ScheduledAI, "connectorChecks": o.ConnectorChecks, "timing": o.Timing}}}},
	}, nil
}

func (f optionForms) Change(ctx context.Context, in setup.Change) setup.Reply {
	s := f.store
	groups, err := f.Groups(ctx)
	if err != nil {
		return setup.Reply{Problem: "Couldn’t read these settings."}
	}
	known := map[string]bool{}
	for _, g := range groups {
		if g.ID == in.Group {
			for _, field := range g.Fields {
				known[field.Key] = true
			}
		}
	}
	for key := range in.Values {
		if !known[key] {
			return setup.Reply{Problem: "Unknown settings. Reload the page."}
		}
	}
	if in.Action != "save" || len(known) == 0 {
		return setup.Reply{Problem: "Unknown action. Reload the page."}
	}
	o, rev, err := s.readOptions(ctx)
	if err != nil {
		return setup.Reply{Problem: "Couldn’t read these settings."}
	}
	if strconv.FormatInt(rev, 10) != in.Rev {
		return setup.Conflict
	}
	// The form's keys are the names in Options.
	data, err := json.Marshal(in.Values)
	if err == nil {
		err = json.Unmarshal(data, &o)
	}
	if err != nil || !o.valid() {
		return setup.Reply{Problem: "Check the numbers. Certainty is above 0 and at most 1."}
	}
	if data, err = json.Marshal(o); err != nil {
		return setup.Reply{Problem: "Couldn’t save this. Try again."}
	}
	tag, err := s.db.Exec(ctx, "UPDATE server_options SET options=$2,rev=rev+1 WHERE rev=$1", rev, data)
	if err != nil {
		return setup.Reply{Problem: "Couldn’t save this. Try again."}
	}
	if tag.RowsAffected() == 0 {
		return setup.Conflict
	}
	s.schedule.options.Store(&o)
	s.changes.notify()
	return setup.Reply{}
}
