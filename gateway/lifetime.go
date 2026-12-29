package gateway

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/home"
)

// How long an approval may wait. A request gets more than a moment only if
// the gateway notices when its subject changes, or if it has none.
const (
	aMoment = 10 * time.Minute
	// Hard to take back, so the intention should still be fresh.
	anHour = time.Hour
	// A chat or a code review moves on, and the gateway does not see how.
	aChat = 4 * time.Hour
	// Google keeps the revision of a document valid for 24 hours. Pip read it
	// before it asked.
	aRevision = 12 * time.Hour
	aDay      = 24 * time.Hour
)

// More than this is not a list the owner reads, it is a flood. The text says so
// to Pip and, if they ask again themselves, to the owner.
const (
	maxOpen  = 30
	maxGroup = 12
	// Ended requests stay for a day. This only bounds memory.
	maxKept = 400
)

// crowded says why no other request fits. Follow-ups count with the owner
// message they go back to. Caller holds c.mu.
func (c *Service) crowded(origin string) string {
	open, group, root := 0, 0, c.family(origin)
	for _, v := range c.reviews {
		if v.State == "pending" {
			open++
			if origin != "" && v.family() == root {
				group++
			}
		}
	}
	switch {
	case open >= maxOpen:
		return "Already " + strconv.Itoa(open) + " requests wait for a decision."
	case group >= maxGroup:
		return "Already " + strconv.Itoa(group) + " requests of this message wait for a decision."
	}
	return ""
}

// reminder is one hour before the deadline of something that others wait for.
// Whatever is asked for and ends within two hours was announced a moment ago.
func reminder(now time.Time, v *review) time.Time {
	if !v.sends() && v.Service != "calendar" || v.Expires.Sub(now) < 2*time.Hour {
		return time.Time{}
	}
	return v.Expires.Add(-time.Hour)
}

// Tools of remote servers that only add something. An answer belongs to a
// conversation that goes on, and a pull request publishes what its branch has
// by then. Any other change there may meet something the gateway cannot read.
var (
	answers   = strings.Fields("add_issue_comment add_reply_to_pull_request_comment create_pull_request PostComment notion-create-comment")
	additions = strings.Fields("CreateIssue notion-create-pages")
)

func lifetime(t target, r rule, workflow bool, seen *sighting) time.Duration {
	switch {
	case workflow, t.Service == home.ID && r.Name == agenttools.HomeControl:
		// The next step of a workflow needs results that are only kept for a
		// moment. A device belongs to the situation in which it was asked for.
		return aMoment
	case r.Read && t.read(r.Tool):
		// Nothing is read before the approval, so nothing can be outdated.
		return aDay
	}
	creates := strings.HasPrefix(r.Name, "create_")
	switch t.Service {
	case "sheets", "tasks":
		return aDay
	case "docs", "slides":
		if creates {
			return aDay
		}
		return aRevision
	case "discord":
		return aChat
	case "slack":
		switch {
		case seen == nil:
			return aMoment
		case seen.read:
			return aDay
		}
		return aChat
	case home.ID:
		tool, _ := agenttools.FindHomeTool(r.Name)
		switch {
		case seen == nil:
			return aMoment
		case tool.Feature == agenttools.FeatureUpdates, tool.Feature == agenttools.FeatureRepairs:
			return aChat
		}
		return aDay
	case "gmail", "calendar", "drive":
		if r.Name == "create_filter" || seen != nil && slices.Contains([]string{"share_file", "trash_file", "delete_event"}, r.Name) {
			return anHour
		}
		if r.Name == "reply" && (seen == nil || !seen.read) {
			return aMoment
		}
		// A conversation can grow. A single message stays what it is.
		if seen != nil || creates || t.Service == "gmail" && strings.Contains(r.Name, "message") && editableField(t.Service, r.Name) == "" {
			return aDay
		}
	case "github", "linear", "notion":
		switch {
		case slices.Contains(answers, r.Name):
			return aChat
		case slices.Contains(additions, r.Name):
			return aDay
		}
	}
	return aMoment
}

// deadline ends a request earlier if its subject is over before.
func deadline(now time.Time, life time.Duration, seen *sighting) time.Time {
	now = now.UTC().Truncate(time.Second)
	if seen != nil && !seen.ends.IsZero() {
		if !seen.ends.After(now) {
			return now.Add(aMoment)
		}
		life = min(life, max(seen.ends.Sub(now).Truncate(time.Second), time.Second))
	}
	return now.Add(life)
}

// earliest of the given times, without those that are missing or over.
func earliest(now time.Time, times ...time.Time) time.Time {
	var out time.Time
	for _, at := range times {
		if at.After(now) && (out.IsZero() || at.Before(out)) {
			out = at
		}
	}
	return out
}

// ends is when a change of this event has no point anymore. An answer helps
// the organizer only before the start. Everything else works until the end.
func (e eventContext) ends(tool string, now, newStart time.Time, zone *time.Location) time.Time {
	from, to := e.span(zone)
	if tool == "respond_to_event" && e.Start.Date == "" {
		return from
	}
	return cmp.Or(earliest(now, to, newStart), to)
}

// endRevoked settles requests whose account or permission is not the same
// anymore. Nobody can approve them, so they must not wait for their deadline,
// hold up their group or keep their arguments. An ended request of an account
// that is gone cannot be asked for again either.
func (c *Service) endRevoked(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lookup := c.linkLookup()
	var batch []*review
	var forgotten []review
	for _, v := range c.reviews {
		if v.State != "pending" && !v.renewable() || v.creating || v.reserving {
			continue
		}
		t, p, err := lookup(v.Query.Account)
		missing := errors.Is(err, errDenied) && t.ID == ""
		if err != nil && !missing || missing && v.Service == "discord" || err == nil && p.Rev == v.rev {
			// It still holds, a file cannot be read, or the session is away.
			continue
		}
		if v.State != "pending" {
			if missing {
				forgotten = append(forgotten, *v)
			}
			continue
		}
		next := *v
		next.State, next.Progress = "expired", "access"
		next.settle()
		batch = append(batch, &next)
	}
	// One by one, because a decision of the owner may win any of them.
	for _, next := range batch {
		if v := c.reviews[next.ID]; v != nil && v.State == "pending" && !v.reserving && c.commit(ctx, []*review{next}) == nil {
			c.Metrics.Review("changed")
		}
	}
	for _, v := range forgotten {
		c.blockResume(v.origin)
		delete(c.reviews, v.ID)
		c.mu.Unlock()
		// It is gone from the list. The worker blanks it within a day anyway.
		_ = c.retire(ctx, v)
		c.mu.Lock()
	}
}
