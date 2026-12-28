package home

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// arguments are the string fields of one tool call.
type arguments map[string]string

// parseFeature accepts only the declared fields of a tool whose feature the
// owner turned on.
func (c *Client) parseFeature(name, raw string, read bool) (arguments, error) {
	tool, ok := agenttools.FindHomeTool(name)
	if !ok || tool.Feature == "" || tool.Read != read || !tool.Offered(c.cfg.Access) {
		return nil, ErrDevice
	}
	in := arguments{}
	if json.Unmarshal([]byte(raw), &in) != nil {
		return nil, ErrRequest
	}
	allowed := map[string]bool{}
	for field := range strings.FieldsSeq(tool.Fields) {
		key, needed := strings.CutSuffix(field, "!")
		allowed[key] = true
		if _, given := in[key]; needed && !given {
			return nil, ErrRequest
		}
	}
	for key, value := range in {
		if !allowed[key] || len(value) > 512 {
			return nil, ErrRequest
		}
	}
	return in, nil
}

// adminCall runs a command that Home Assistant reserves for administrators.
func (s *session) adminCall(ctx context.Context, kind string, fields map[string]any, out any) error {
	if !s.admin {
		return ErrAdmin
	}
	err := s.call(ctx, kind, fields, out)
	if errors.Is(err, ErrDevice) {
		return ErrAdmin
	}
	return err
}

// Read answers a reading tool of an optional feature. Times are in zone.
func (c *Client) Read(ctx context.Context, tool, raw string, zone *time.Location) (string, error) {
	in, err := c.parseFeature(tool, raw, true)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s, err := c.dial(ctx)
	if err != nil {
		return "", err
	}
	defer s.close()
	read := map[string]func(context.Context, *session, arguments, *time.Location) (any, error){
		agenttools.HomeStatistics: c.listStatistics, agenttools.HomeStatistic: c.readStatistics,
		agenttools.HomeTraces: c.listTraces, agenttools.HomeTrace: c.readTrace,
		agenttools.HomeLogs: c.readLogs, agenttools.HomeRepairs: c.listRepairs, agenttools.HomeAreas: c.listAreas,
		agenttools.HomeUpdates: c.listUpdates, agenttools.HomeReleaseNotes: c.readNotes,
	}[tool]
	if read == nil {
		return "", ErrRequest
	}
	out, err := read(ctx, s, in, zone)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(out)
	return string(data), err
}

// A Change is what the owner reviews. State covers everything the approval
// shows, so any difference at the time of running makes it stale.
type Change struct {
	Title, Effect string
	Fields        []connector.ApprovalField
	Destructive   bool
	State         string
}

func (c *Change) add(label, value string) {
	if value != "" {
		c.Fields = append(c.Fields, connector.ApprovalField{Label: label, Value: value})
	}
}

// A plan is one exact change against the state it was made from.
type plan struct {
	Change
	run func(context.Context, *session) connector.Receipt
}

func (c *Client) plan(ctx context.Context, s *session, tool string, in arguments) (plan, error) {
	switch tool {
	case agenttools.HomeIgnoreRepair:
		return c.planRepair(ctx, s, in)
	case agenttools.HomeInstallUpdate:
		return c.planUpdate(ctx, s, in)
	}
	return c.planArea(ctx, s, tool, in)
}

// Prepare checks a change against the live home before the owner sees it. It
// changes nothing.
func (c *Client) Prepare(ctx context.Context, tool, raw string) (Change, error) {
	in, err := c.parseFeature(tool, raw, false)
	if err != nil {
		return Change{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, err := c.dial(ctx)
	if err != nil {
		return Change{}, err
	}
	defer s.close()
	p, err := c.plan(ctx, s, tool, in)
	return p.Change, err
}

// Apply runs an approved change once. state is what the owner saw. Like
// Control, it asks permit right before the request leaves, never sends twice
// and reports a lost answer as unknown.
func (c *Client) Apply(ctx context.Context, tool, raw, state string, permit func() bool) connector.Receipt {
	failed := func(reason string) connector.Receipt {
		return connector.Receipt{Outcome: "failed", Reason: reason}
	}
	in, err := c.parseFeature(tool, raw, false)
	if err != nil {
		return failed("unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	s, err := c.dial(ctx)
	if err != nil {
		return failed("unavailable")
	}
	defer s.close()
	p, err := c.plan(ctx, s, tool, in)
	if errors.Is(err, ErrUnavailable) || errors.Is(err, ErrAdmin) {
		return failed("unavailable")
	}
	if err != nil || p.State != state {
		return failed("changed")
	}
	if ctx.Err() != nil || permit == nil || !permit() {
		return failed("unavailable")
	}
	return p.run(ctx, s)
}

// write sends one registry command and checks its effect in a fresh read.
// Home Assistant applies these at once or refuses them as a whole.
func write(kind string, fields map[string]any, check func(context.Context, *session) (observed string, ok bool, err error)) func(context.Context, *session) connector.Receipt {
	return func(ctx context.Context, s *session) connector.Receipt {
		unknown := connector.Receipt{Outcome: "unknown", Reason: "unconfirmed"}
		switch err := s.call(ctx, kind, fields, nil); {
		case errors.Is(err, ErrRejected), errors.Is(err, ErrDevice):
			return connector.Receipt{Outcome: "failed", Reason: "rejected"}
		case err != nil:
			return unknown
		}
		observed, ok, err := check(ctx, s)
		if err != nil || !ok {
			return unknown
		}
		return connector.Receipt{Outcome: "completed", Reason: "verified", Observed: clip(observed, 200)}
	}
}

// names lists what a change touches, within what an approval can show.
func names(list []string) string {
	slices.Sort(list)
	const shown = 40
	if more := len(list) - shown; more > 0 {
		return strings.Join(list[:shown], "\n") + fmt.Sprintf("\nand %d more", more)
	}
	return strings.Join(list, "\n")
}
