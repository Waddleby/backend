package chat

import (
	"context"
	"encoding/json/v2"
	"errors"

	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// The scheduler only checks local deadlines on each tick. The gateway opens
// a provider connection after this worker claims a due, opted-in route.
func (s *Store) PollGateway(ctx context.Context) error {
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		case <-s.pollNow:
		}
		// Planning and individual routes report their own failures.
		_ = s.pollOnce(ctx)
		timer.Reset(15 * time.Second)
	}
}

func (s *Store) PollStatuses(ctx context.Context) (map[string]PollStatus, error) {
	rows, err := s.db.Query(ctx, `SELECT route,principal,last_success,next_check,reason,failures FROM mcp_polls`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PollStatus{}
	for rows.Next() {
		var id string
		var p PollStatus
		if err = rows.Scan(&id, &p.Principal, &p.LastSuccess, &p.NextCheck, &p.Reason, &p.Failures); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// Services announce every save of an open document and every read of a mail.
// Collect a burst into one check.
func eventGap(service string) time.Duration {
	switch service {
	case "drive":
		return 2 * time.Minute
	case "gmail", "calendar", "github", "linear":
		return 10 * time.Second
	}
	return 0
}

type pollPlan struct {
	source                turn.ToolAccount
	work, night, offHours bool
}

func (p pollPlan) interval(now time.Time, quiet int) (time.Duration, string) {
	switch p.source.Service {
	case "weather":
		return 30 * time.Minute, "regular"
	case "holidays":
		return 6 * time.Hour, "regular"
	case "maps", "feeds":
		return time.Hour, "regular"
	case "sbb":
		if now.Before(p.source.FastUntil) {
			return time.Minute, "waiting"
		}
		return 15 * time.Minute, "regular"
	}
	switch {
	case now.Before(p.source.FastUntil):
		return time.Minute, "waiting"
	case p.night:
		return 30 * time.Minute, "overnight"
	case p.offHours:
		return 15 * time.Minute, "outside_work"
	case quiet >= 3:
		return 15 * time.Minute, "low_activity"
	case p.source.Service == "calendar":
		return 10 * time.Minute, "calendar"
	case p.work:
		return 3 * time.Minute, "work"
	default:
		return 5 * time.Minute, "regular"
	}
}

func (s *Store) pollPlans(ctx context.Context) ([]pollPlan, []turn.ToolAccount, error) {
	var paused, during bool
	var areas map[string]AreaRule
	now := s.schedule.now()
	local := now
	if s.schedule.zone != nil {
		local = now.In(s.schedule.zone)
	}
	if err := s.db.QueryRow(ctx, `SELECT paused,work_end(cfg,$1::text::timestamp) IS NOT NULL,cfg.areas FROM chat_automation CROSS JOIN attention_settings cfg`, wall(local)).Scan(&paused, &during, &areas); err != nil || paused {
		return nil, nil, err
	}
	raw, err := s.Gateway(ctx, turn.Scope{Scheduled: true}, turn.ToolQuery{Action: "list_mcp_tools"})
	var accounts []turn.ToolAccount
	if err != nil || json.Unmarshal([]byte(raw.Text), &accounts) != nil || accounts == nil {
		return nil, nil, ErrWorkInvalid
	}
	active := []string{}
	var plans []pollPlan
	for _, a := range accounts {
		if !a.Poll || a.Principal == "" || turn.PollTool(a.Service) == "" || !slices.Contains(a.Read, turn.PollTool(a.Service)) {
			continue
		}
		// A repository with other hours keeps the whole account on regular checks.
		var mixed bool
		if err := s.db.QueryRow(ctx, `SELECT mcp_area($1,$2),EXISTS(SELECT FROM repository_areas r CROSS JOIN attention_settings cfg
 WHERE r.route=$1 AND r.principal=$2 AND cfg.areas->r.area->>'mode' IS DISTINCT FROM 'work')`, a.ID, "mcp:"+a.Principal).Scan(&a.Area, &mixed); err != nil {
			return nil, nil, err
		}
		active = append(active, a.ID)
		mode := areas[a.Area].Mode
		work := !mixed && (mode == "work" || mode == "" && a.Area == "work")
		plans = append(plans, pollPlan{source: a, work: work, offHours: work && !during, night: s.schedule.quiet(now)})
	}
	// An explicitly disabled source must start quietly when re-enabled.
	if _, err = s.db.Exec(ctx, "DELETE FROM mcp_polls WHERE NOT (route=ANY($1::text[]))", active); err != nil {
		return nil, nil, err
	}
	return plans, accounts, nil
}

func (s *Store) pollOnce(ctx context.Context) error {
	plans, accounts, err := s.pollPlans(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Metrics.Warn("poll_cycle", err)
		}
		return err
	}
	var jobs errgroup.Group
	jobs.SetLimit(4)
	for _, plan := range plans {
		jobs.Go(func() error {
			err := s.checkRoute(ctx, plan)
			if err != nil && ctx.Err() == nil {
				if _, ok := errors.AsType[delayedPoll](err); ok {
					s.Metrics.LogWarning("poll", err)
				} else {
					s.Metrics.Warn("poll", err)
				}
			}
			return err
		})
	}
	asks := requestSources(accounts)
	if err := s.forgetRequests(ctx, asks); err != nil {
		return err
	}
	for _, source := range asks {
		jobs.Go(func() error {
			if err := s.scanSent(ctx, source); err != nil && ctx.Err() == nil {
				s.Metrics.LogWarning("sent_mail", err)
			}
			return nil
		})
	}
	if source, ok := departureSource(plans); ok {
		jobs.Go(func() error {
			if err := s.planDepartures(ctx, source); err != nil && ctx.Err() == nil {
				s.Metrics.LogWarning("departure", err)
			}
			return nil
		})
	}
	return jobs.Wait()
}

type pollClaim struct {
	pollPlan
	id, principal, lease string
	last                 *time.Time
	quiet, failures      int
	cursor               pollCursor
	// Login codes by resource. They stay out of the stored cursor.
	found map[string]mailCode
}

func (s *Store) claimPoll(ctx context.Context, plan pollPlan) (*pollClaim, error) {
	a := plan.source
	id, _, _ := strings.Cut(a.ID, ".")
	c := &pollClaim{pollPlan: plan, id: id, principal: "mcp:" + a.Principal, lease: newID()}
	now := s.schedule.now()
	claimed := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO mcp_polls(route,connector,principal,next_check,reason,revision)
 VALUES($1,$2,$3,$4,'initial',$5) ON CONFLICT(route) DO NOTHING`, a.ID, id, c.principal, now, a.Revision)
		if err != nil {
			return err
		}
		var busy, webhook bool
		var next time.Time
		var principal, reason, rev string
		err = tx.QueryRow(ctx, `SELECT principal,revision,last_success,next_check,reason,quiet_checks,failures,checkpoint,
 coalesce(lease_until>now(),false),webhook_due FROM mcp_polls WHERE route=$1 FOR UPDATE`, a.ID).Scan(&principal, &rev, &c.last, &next, &reason, &c.quiet, &c.failures, &c.cursor, &busy, &webhook)
		if err != nil || busy {
			return err
		}
		if principal != c.principal {
			c.last = nil
			c.quiet = 0
			c.failures = 0
			c.cursor = pollCursor{}
		} else {
			if c.failures > 0 || c.cursor.Next != "" || c.cursor.Gmail.More() {
				if next.After(now) {
					return nil
				}
			} else if c.last != nil && webhook && c.last.Add(eventGap(a.Service)).After(now) {
				return nil // Still marked as due for a later tick.
			} else if c.last != nil && !webhook {
				interval, why := plan.interval(now, c.quiet)
				due := c.last.Add(interval)
				if due.After(now) {
					if !due.Equal(next) || why != reason || rev != a.Revision {
						_, err = tx.Exec(ctx, "UPDATE mcp_polls SET next_check=$2,reason=$3,revision=$4 WHERE route=$1", a.ID, due, why, a.Revision)
					}
					return err
				}
			}
		}
		if rev != a.Revision && a.Service != "gmail" {
			c.cursor = pollCursor{Since: c.cursor.Since}
		}
		_, err = tx.Exec(ctx, `UPDATE mcp_polls SET webhook_due=false,principal=$2,revision=$3,lease=$4,lease_until=now()+interval '100 seconds',
 last_success=$5,failures=$6,quiet_checks=$7,checkpoint=$8 WHERE route=$1`, a.ID, c.principal, a.Revision, c.lease, c.last, c.failures, c.quiet, c.cursor)
		claimed = err == nil
		return err
	})
	if !claimed {
		return nil, err
	}
	return c, err
}

func (s *Store) checkRoute(ctx context.Context, p pollPlan) error {
	c, err := s.claimPoll(ctx, p)
	if err != nil || c == nil {
		return err
	}
	if p.source.Service == "gmail" {
		return s.checkGmail(ctx, c)
	}
	a := p.source
	scan := &c.cursor
	if scan.Next == "" {
		scan.Started = s.schedule.now()
		if scan.Since.IsZero() {
			scan.Since = scan.Started
		}
		scan.Page = 1
	}
	seen := make(map[string]bool, len(scan.Rows))
	for _, r := range scan.Rows {
		seen[r.ID] = true
	}
	scope := turn.Scope{Scheduled: true, PollRevision: a.Revision}
	for range 3 {
		args := scan.arguments(a.Service)
		if a.Service == "calendar" && a.Notes != "" {
			args = scan.calendarArguments(scan.Started.Add(-4 * time.Hour))
		}
		q := turn.ToolQuery{Action: "call_mcp_tool", Account: a.ID, Tool: turn.PollTool(a.Service), Arguments: args}
		if a.Service == "calendar" {
			q.Action = turn.CalendarPoll
		}
		data, e := s.Gateway(ctx, scope, q)
		if e != nil {
			return s.delayPoll(ctx, c, e)
		}
		rows, next, ok := scan.readPage(a.Service, data.Text, scan.Page)
		if !ok || next != "" && next == scan.Next {
			return s.delayPoll(ctx, c, ErrWorkInvalid)
		}
		for _, r := range rows {
			if !r.Valid() {
				return s.delayPoll(ctx, c, ErrWorkInvalid)
			}
			if !seen[r.ID] {
				seen[r.ID] = true
				scan.Rows = append(scan.Rows, r)
			}
		}
		if len(scan.Rows) > 1000 || scan.Page > 100 {
			return s.delayPoll(ctx, c, ErrWorkInvalid)
		}
		if next == "" {
			return s.completePoll(ctx, c)
		}
		scan.Next = next
		scan.Page++
	}
	return s.deferPoll(ctx, c, "catch_up", s.schedule.now().Add(time.Minute))
}

type delayedPoll struct{ error }

func (e delayedPoll) Unwrap() error { return e.error }

func (s *Store) delayPoll(ctx context.Context, c *pollClaim, cause error) error {
	c.failures = min(c.failures+1, 7)
	next := s.schedule.now().Add(min(time.Hour, time.Minute<<(c.failures-1)))
	reason := "retry"
	if delay, ok := errors.AsType[turn.GatewayDelay](cause); ok {
		reason = "rate_limit"
		if delay.Until.After(next) {
			next = delay.Until
		}
	} else if c.failures > 1 || errors.Is(cause, ErrWorkInvalid) {
		// A stale continuation is recoverable from the last completed window.
		if c.source.Service == "gmail" {
			// Restart the failed page chain without advancing the last history watermark.
			if c.cursor.Gmail.Recovery {
				c.cursor.Gmail = turn.GmailCursor{}
			} else {
				c.cursor.Gmail = turn.GmailCursor{HistoryID: c.cursor.Gmail.HistoryID}
			}
		} else {
			c.cursor = pollCursor{Since: c.cursor.Since}
		}
	}
	if err := s.deferPoll(ctx, c, reason, next); err != nil {
		return err
	}
	return delayedPoll{cause}
}
func (s *Store) deferPoll(ctx context.Context, c *pollClaim, reason string, next time.Time) error {
	tag, err := s.db.Exec(ctx, `UPDATE mcp_polls SET failures=$3,next_check=$4,reason=$5,checkpoint=$6,lease=NULL,lease_until=NULL WHERE route=$1 AND lease=$2`, c.source.ID, c.lease, c.failures, next, reason, c.cursor)
	if err == nil && tag.RowsAffected() == 1 {
		if reason == "catch_up" {
			reason = "deferred"
		}
		s.Metrics.Count("poll", reason)
	}
	return err
}

// Publish the merged inventory and its changed revisions in the same
// transaction as the checkpoint. Never infer deletion from an absent row.
func (s *Store) completePoll(ctx context.Context, c *pollClaim) error {
	var outcome string
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var current bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcp_polls WHERE route=$1 AND lease=$2 AND lease_until>now()) AND NOT (SELECT paused FROM chat_automation)`, c.source.ID, c.lease).Scan(&current); err != nil || !current {
			return false, err
		}
		var prior []connector.Resource
		err := tx.QueryRow(ctx, "SELECT resources FROM connector_accounts WHERE id=$1 AND account=$2 FOR UPDATE", c.id, c.principal).Scan(&prior)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if err := tx.QueryRow(ctx, "SELECT mcp_area($1,$2)", c.source.ID, c.principal).Scan(&c.source.Area); err != nil {
			return false, err
		}
		a := connector.Account{ID: c.id, User: c.principal, Label: c.source.Name, Context: connector.AccountContext{Area: c.source.Area}}
		now := s.schedule.now()
		if c.source.Service == "calendar" {
			if err := c.rememberOpenings(ctx, tx, prior, now); err != nil {
				return false, err
			}
			for _, r := range c.cursor.Rows {
				if m := r.Meeting; m != nil && m.Series != "" {
					m.Series = signature(c.source.ID, c.principal, c.source.Revision, c.source.Notes, c.source.NotesRev, m.Series)
				}
			}
		}
		if c.source.Service == "calendar" && c.source.Notes != "" {
			if err := s.queueRecaps(ctx, tx, c, prior, now); err != nil {
				return false, err
			}
			c.cursor.Rows = slices.DeleteFunc(c.cursor.Rows, func(r connector.Resource) bool {
				v, ok := parseAppointment(r.State, s.schedule.zone)
				return ok && !v.end.After(now)
			})
		}
		if c.source.Service == "calendar" {
			if err := c.storePlaces(ctx, tx, now); err != nil {
				return false, err
			}
		}
		if c.source.Service == "feeds" {
			if err := c.storeArticles(ctx, tx, now); err != nil {
				return false, err
			}
		}
		a.Resources = slices.Clone(c.cursor.Rows)
		// In a shared Google grant only the completed stream is replaced.
		if c.source.Service == "gmail" || c.source.Service == "calendar" {
			other := "calendar:"
			if c.source.Service == "calendar" {
				other = "mail:"
			}
			for _, r := range prior {
				if strings.HasPrefix(r.ID, other) {
					a.Resources = append(a.Resources, r)
				}
			}
			if c.source.Service == "gmail" {
				a.Resources = keepRecentMail(a.Resources, prior)
			}
		}
		if a.Resources, err = c.keepWaiting(ctx, tx, a.Resources, prior); err != nil {
			return false, err
		}
		if !a.Valid() {
			return false, ErrWorkInvalid
		}
		var codes []mailCode
		changed, err := updateInventory(ctx, tx, connector.Call{Account: a})
		if err != nil {
			return false, err
		}
		// The gateway forgets addresses on restart. Keep the last one until then.
		if c.source.Address != "" {
			tag, err := tx.Exec(ctx, "UPDATE connector_accounts SET address=$3 WHERE id=$1 AND account=$2 AND address<>$3", c.id, c.principal, c.source.Address)
			if err != nil {
				return false, err
			}
			changed = changed || tag.RowsAffected() > 0
		}
		if c.last != nil {
			c.quiet = min(c.quiet+1, 3)
			known := make(map[string]connector.Resource, len(prior))
			for _, previous := range prior {
				known[previous.ID] = previous
			}
			for _, r := range c.cursor.Rows {
				previous, seen := known[r.ID]
				if seen && previous.Version == r.Version {
					continue
				}
				c.quiet = 0
				item := connector.Observation{ID: pollHash(r.ID + r.Version), Resource: r.ID, Version: r.Version, Text: r.State, At: now, Later: c.canWait(r, now, s.schedule.zone), Settled: c.cursor.Settled[r.ID]}
				if previous.State != r.State {
					item.Previous = previous.State
				}
				recorded, err := s.recordEvent(ctx, tx, a, connector.Event{ID: item.ID, Text: "MCP update", Items: []connector.Observation{item}}, now)
				if err != nil {
					return false, err
				}
				if code, ok := c.found[r.ID]; ok && recorded {
					codes = append(codes, code)
				}
			}
		}
		if len(codes) > 0 {
			if err := s.tellCodes(ctx, tx, c, codes, now); err != nil {
				return false, err
			}
			changed = true
		}
		if c.source.Service == "gmail" && s.screening().Mode != "" {
			asked, err := s.askSignIns(ctx, tx, now)
			if err != nil {
				return false, err
			}
			changed = changed || asked
		}
		workChanged, err := c.storeWork(ctx, tx, now)
		if err != nil {
			return false, err
		}
		changed = changed || workChanged
		interval, why := c.interval(now, c.quiet)
		checkpoint := pollCursor{Since: c.cursor.Started, Gmail: c.cursor.Gmail}
		last := &now
		if checkpoint.Gmail.More() {
			// Commit this batch and its continuation together. Keep the previous
			// completed window available for recovery if the page token expires.
			checkpoint.Since = c.cursor.Since
			checkpoint.Started = c.cursor.Started
			last = c.last
			interval, why = time.Minute, "catch_up"
		}
		tag, err := tx.Exec(ctx, `UPDATE mcp_polls SET last_success=$3,next_check=$4,reason=$5,quiet_checks=$6,failures=0,checkpoint=$7,lease=NULL,lease_until=NULL
 WHERE route=$1 AND lease=$2`, c.source.ID, c.lease, last, now.Add(interval), why, c.quiet, checkpoint)
		if err == nil && tag.RowsAffected() != 1 {
			return false, ErrWorkChanged
		}
		outcome = "ok"
		if checkpoint.Gmail.More() {
			outcome = "deferred"
		}
		return changed, err
	})
	if err == nil && outcome != "" {
		s.Metrics.Count("poll", outcome)
	}
	return err
}

// An incremental inbox read returns only new messages. Keep the latest ones
// as evidence for later changes, newest first, without growing the snapshot.
func keepRecentMail(rows, prior []connector.Resource) []connector.Resource {
	const limit = 50
	count := 0
	seen := make(map[string]bool, len(rows))
	for _, r := range rows {
		seen[r.ID] = true
		if strings.HasPrefix(r.ID, "mail:") {
			count++
		}
	}
	for _, r := range prior {
		if count >= limit {
			break
		}
		if strings.HasPrefix(r.ID, "mail:") && !seen[r.ID] {
			rows = append(rows, r)
			count++
		}
	}
	return rows
}

// Gmail revisions are message IDs, not thread IDs. Several replies can
// arrive in one thread between checks. The SQL revision index deduplicates
// the overlap when an expired history ID requires an inbox rescan.
func (s *Store) checkGmail(ctx context.Context, c *pollClaim) error {
	scan := c.cursor
	if !scan.Gmail.More() {
		scan.Started = s.schedule.now()
	}
	scan.Rows, scan.Later = nil, map[string]bool{}
	scope := turn.Scope{Scheduled: true, PollRevision: c.source.Revision}
	seen := map[string]bool{}
	codes := map[string]mailCode{}
	for range 3 {
		req := turn.GmailRequest{Cursor: scan.Gmail, Since: scan.Since}
		args, err := json.Marshal(req)
		if err != nil {
			return s.delayPoll(ctx, c, err)
		}
		data, err := s.Gateway(ctx, scope, turn.ToolQuery{Action: turn.GmailPoll, Account: c.source.ID, Tool: turn.PollTool("gmail"), Arguments: string(args)})
		if err != nil {
			return s.delayPoll(ctx, c, err)
		}
		var page turn.GmailPage
		if json.Unmarshal([]byte(data.Text), &page, json.RejectUnknownMembers(true)) != nil || page.Cursor.HistoryID == "" || page.Cursor.More() && page.Cursor == scan.Gmail {
			return s.delayPoll(ctx, c, ErrWorkInvalid)
		}
		for _, m := range page.Messages {
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			state := strings.TrimSpace(m.From + " · " + m.Subject)
			if len(state) > 160 {
				state = strings.ToValidUTF8(state[:160], "")
			}
			r := connector.Resource{ID: "mail:" + m.ID, Thread: m.Thread, Version: pollHash(m.ID), State: state}
			if m.ID == "" || m.Thread == "" || !r.Valid() {
				return s.delayPoll(ctx, c, ErrWorkInvalid)
			}
			scan.Rows = append(scan.Rows, r)
			scan.Later[r.ID] = m.Automated
			if m.Code != "" {
				codes[r.ID] = mailCode{r.ID, m.From, m.Code}
			}
		}
		scan.Gmail = page.Cursor
		if !scan.Gmail.More() {
			break
		}
	}
	c.cursor = scan
	c.found = codes
	return s.completePoll(ctx, c)
}
