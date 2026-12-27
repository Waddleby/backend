package gateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/t3code"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

var codingTools = func() []toolSpec {
	var specs []toolSpec
	for _, tool := range agenttools.CodingTools {
		specs = append(specs, toolSpec{tool.Name, "allow", tool.Description, tool.Fields})
	}
	return specs
}()

type codingQueue interface {
	Coding(context.Context, connector.CodingReport) error
}

const (
	codingTick = 5 * time.Second
	// T3 Code asks clients to poll every 30 seconds and says so in each reply.
	codingEvery = 30 * time.Second
	// A complete look covers renamed threads and pull requests, which send no
	// event, and anything an event got wrong.
	codingFull = 5 * time.Minute
	codingAge  = 14 * 24 * time.Hour
	// A laptop that sleeps for a moment is not worth a changed card.
	codingLost = 5 * time.Minute
)

// A selection names the shared projects of one computer. Another computer at
// the same address starts empty.
type codingSelection struct {
	Rev         string            `json:"rev"`
	Environment string            `json:"environment"`
	Projects    map[string]string `json:"projects"` // ID to title
}

// The cursors belong to one sign-in and one selection.
type codingCursor struct {
	Key string            `json:"key"`
	At  map[string]string `json:"at"`
}

type codingHost struct {
	codingLinks map[string]*codingLink
	codingWake  chan struct{}
	// Sessions of removed or replaced sign-ins, to end at the server.
	codingEnded []codingSession
}
type codingSession struct{ url, token string }

// A link is what the gateway remembers of one account between two looks. Its
// key covers everything that decides what may be read.
type codingLink struct {
	key       string
	next      time.Time
	full      time.Time
	failed    time.Time
	lost      bool
	refused   bool
	cursors   map[string]string
	rows      map[string]t3code.Row
	cards     map[string]agenttools.CodingThread
	questions map[string][]agenttools.CodingQuestion
	open      []connector.CodingInput
}

func (c *Service) codingSelection(e settings.Entry) (codingSelection, error) {
	s, err := settings.Read[codingSelection](c.policyDir(), "coding-"+e.ID)
	if err != nil || s.Environment != e.Credentials["environment"] {
		return codingSelection{}, err
	}
	return s, nil
}

func codingGrant(e settings.Entry) t3code.Grant {
	var g t3code.Grant
	_ = json.Unmarshal([]byte(e.Token), &g)
	return g
}

func codingKey(e settings.Entry, s codingSelection) string {
	return digest(strings.Join([]string{e.ID, e.URL, e.GrantID, e.Credentials["environment"], s.Rev}, "\x00"))
}

// Caller holds c.mu.
func (c *Service) codingEntries() ([]settings.Entry, error) {
	f, err := settings.Read[settings.File](c.accountDir(t3code.ID), "config")
	return f.Entries, err
}

// Caller holds c.mu.
func (c *Service) codingEntry(id string) (settings.Entry, error) {
	entries, err := c.codingEntries()
	if err != nil {
		return settings.Entry{}, err
	}
	i := slices.IndexFunc(entries, func(e settings.Entry) bool { return e.ID == id })
	if i < 0 {
		return settings.Entry{}, errDenied
	}
	return entries[i], nil
}

// Caller holds c.mu.
func (c *Service) wakeCoding() {
	if c.codingWake == nil {
		c.codingWake = make(chan struct{}, 1)
	}
	select {
	case c.codingWake <- struct{}{}:
	default:
	}
}

// RunCoding follows the shared projects of every linked T3 Code server. All
// requests go out from here, so the server needs no way back in.
func (c *Service) RunCoding(ctx context.Context) error {
	c.mu.Lock()
	c.wakeCoding()
	wake := c.codingWake
	c.mu.Unlock()
	ticker := time.NewTicker(codingTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-ticker.C:
		}
		c.endCodingSessions(ctx)
		c.checkCoding(ctx, time.Now())
	}
}

func (c *Service) endCodingSessions(ctx context.Context) {
	c.mu.Lock()
	ended := c.codingEnded
	c.codingEnded = nil
	c.mu.Unlock()
	for _, s := range ended {
		stop, cancel := context.WithTimeout(ctx, 5*time.Second)
		t3code.Revoke(stop, s.url, s.token)
		cancel()
	}
}

type codingJob struct {
	entry     settings.Entry
	selection codingSelection
	link      *codingLink
}

func (c *Service) codingJobs(now time.Time) []codingJob {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := c.codingEntries()
	if err != nil {
		return nil
	}
	links := map[string]*codingLink{}
	var jobs []codingJob
	for _, e := range entries {
		s, err := c.codingSelection(e)
		if err != nil {
			continue
		}
		key := codingKey(e, s)
		link := c.codingLinks[e.ID]
		if link == nil || link.key != key {
			link = &codingLink{key: key, cursors: map[string]string{}, rows: map[string]t3code.Row{}, cards: map[string]agenttools.CodingThread{},
				questions: map[string][]agenttools.CodingQuestion{}}
			if saved, err := settings.Read[codingCursor](c.policyDir(), "coding-cursor-"+e.ID); err == nil && saved.Key == key && saved.At != nil {
				link.cursors = saved.At
			}
		}
		links[e.ID] = link
		if !link.next.After(now) && !link.refused {
			jobs = append(jobs, codingJob{e, s, link})
		}
	}
	c.codingLinks = links
	return jobs
}

func (c *Service) checkCoding(ctx context.Context, now time.Time) {
	var group errgroup.Group
	group.SetLimit(3)
	for _, job := range c.codingJobs(now) {
		group.Go(func() error {
			look, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			err := c.followCoding(look, job, now)
			if ctx.Err() == nil {
				c.settleCoding(ctx, job, err, now)
			}
			return nil
		})
	}
	_ = group.Wait()
}

// Only this account's job touches the link outside c.mu.
func (c *Service) settleCoding(ctx context.Context, job codingJob, err error, now time.Time) {
	link, report := job.link, c.codingReport(job)
	issue := ""
	switch {
	case err == nil:
		if !link.failed.IsZero() {
			slog.Info("T3 Code reachable again")
		}
		link.failed, link.lost = time.Time{}, false
	case errors.Is(err, t3code.ErrSignIn):
		report.SignedOut, issue = true, "sign_in"
		if c.sendCoding(ctx, job, report) == nil {
			link.refused = true // until the owner signs in again
		}
		link.next = now.Add(codingEvery)
	default:
		if link.failed.IsZero() {
			link.failed = now
			slog.Warn("T3 Code unavailable, retrying", "error", err)
		}
		link.next = now.Add(min(5*time.Minute, max(codingEvery, now.Sub(link.failed)/2)))
		if !link.lost && now.Sub(link.failed) >= codingLost {
			report.Unreachable = true
			link.lost = c.sendCoding(ctx, job, report) == nil
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accessIssues == nil {
		c.accessIssues = map[string]string{}
	}
	key := codingTarget(job.entry).binding()
	if issue == "" {
		delete(c.accessIssues, key)
	} else {
		c.accessIssues[key] = issue
	}
}

func (c *Service) codingReport(job codingJob) connector.CodingReport {
	e := job.entry
	return connector.CodingReport{Account: connector.Account{ID: e.ID, User: "t3code:" + e.Credentials["environment"], Label: e.Name, Context: e.AccountContext},
		Shared: slices.Sorted(values(job.selection.Projects)), Expires: codingGrant(e).Expires}
}

func values(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for _, v := range m {
			if !yield(v) {
				return
			}
		}
	}
}

var errCodingChanged = errors.New("T3 Code account changed")

// The worker must not receive anything after the owner stopped sharing it. An
// edit takes grants first, so it waits for a delivery that already started.
func (c *Service) sendCoding(ctx context.Context, job codingJob, r connector.CodingReport) error {
	c.grants.RLock()
	defer c.grants.RUnlock()
	c.mu.Lock()
	active := c.codingLinks[job.entry.ID] == job.link
	if e, err := c.codingEntry(job.entry.ID); err != nil {
		active = false
	} else if s, err := c.codingSelection(e); err != nil || codingKey(e, s) != job.link.key {
		active = false
	}
	c.mu.Unlock()
	queue, ok := c.Store.(codingQueue)
	if !active || !ok {
		return errCodingChanged
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return queue.Coding(ctx, r)
}

func (c *Service) followCoding(ctx context.Context, job codingJob, now time.Time) error {
	link := job.link
	grant := codingGrant(job.entry)
	if !grant.Expires.IsZero() && !now.Before(grant.Expires) {
		return t3code.ErrSignIn
	}
	client, err := t3code.New(job.entry.URL, grant.Token)
	if err != nil {
		return t3code.ErrSignIn
	}
	link.next = now.Add(codingEvery)
	look := link.full.IsZero() || now.Sub(link.full) >= codingFull || len(link.open) > 0 || link.lost
	next := map[string]string{}
	var events []t3code.Event
	for _, name := range t3code.Events {
		feed, err := client.Poll(ctx, name, link.cursors[name])
		if err != nil {
			return err
		}
		next[name] = feed.Cursor
		if feed.Next > codingEvery {
			link.next = now.Add(min(codingFull, feed.Next))
		}
		look = look || feed.Gap
		for _, e := range feed.Events {
			if job.selection.Projects[e.Project] != "" {
				events = append(events, e)
				look = true
			}
		}
	}
	if !look {
		return nil // Nothing to tell. The old cursors still cover this.
	}
	report := c.codingReport(job)
	if err := link.look(ctx, client, job, &report, events, now); err != nil {
		return err
	}
	if err := c.sendCoding(ctx, job, report); err != nil {
		if errors.Is(err, errCodingChanged) {
			return nil
		}
		slog.Warn("T3 Code report not stored, trying again", "error", err)
		return nil // The cursors stay, so the same events come again.
	}
	link.full, link.open, link.cursors = now, report.Open, next
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.codingLinks[job.entry.ID] == link {
		if err := settings.Save(c.policyDir(), "coding-cursor-"+job.entry.ID, codingCursor{Key: link.key, At: next}); err != nil {
			slog.Warn("T3 Code position not saved", "error", err)
		}
	}
	return nil
}

func codingInput(kind string, parts ...string) string {
	return kind + "_" + digest(strings.Join(parts, "\x00"))[:32]
}

// look reads the shared projects and fills the report. It opens a thread only
// if the list shows a change that the card or a question depends on.
func (link *codingLink) look(ctx context.Context, client *t3code.Client, job codingJob, report *connector.CodingReport, events []t3code.Event, now time.Time) error {
	first := link.full.IsZero()
	type found struct {
		t3code.Row
		project string
	}
	var rows []found
	for id, title := range job.selection.Projects {
		list, err := client.Threads(ctx, id, 40)
		if errors.Is(err, t3code.ErrRequest) {
			continue // The project is gone. Its threads end with it.
		}
		if err != nil {
			return err
		}
		for _, r := range list {
			if now.Sub(r.Updated) < codingAge || r.Waiting {
				rows = append(rows, found{r, title})
			}
		}
	}
	slices.SortFunc(rows, func(a, b found) int {
		if a.Waiting != b.Waiting {
			if a.Waiting {
				return -1
			}
			return 1
		}
		return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(a.ID, b.ID))
	})
	rows = rows[:min(len(rows), connector.CodingThreadLimit)]

	ended := map[string]t3code.Event{}
	for _, e := range events {
		switch e.Type {
		case t3code.Settled:
			ended[e.Thread] = e // The last run of a thread speaks for it.
		case t3code.Resolved:
			if report.Closed == nil {
				report.Closed = map[string]string{}
			}
			id := codingInput("q", e.Thread, e.Request)
			if e.Kind == "approval" {
				id = codingInput("a", e.Thread)
			}
			report.Closed[id] = e.Resolution
		}
	}

	seen := map[string]t3code.Row{}
	cards := map[string]agenttools.CodingThread{}
	asked := map[string][]agenttools.CodingQuestion{}
	reads := 0
	for _, r := range rows {
		old, known := link.rows[r.ID]
		card, drawn := link.cards[r.ID]
		_, finished := ended[r.ID]
		busy := r.State() == "working"
		changed := !known || r.Changed(old) || r.project != card.Project
		if r.Waiting || finished || changed && (!first || busy || now.Sub(r.Updated) < 24*time.Hour) && reads < 30 {
			reads++
			page, err := client.Read(ctx, r.ID, 0, 6, 4000)
			if errors.Is(err, t3code.ErrRequest) || err == nil && page.Project != r.Project {
				continue
			}
			if err != nil {
				return err
			}
			head := page.Row
			head.Blocked, head.Background, head.Pulls = r.Blocked, r.Background, r.Pulls
			card = head.Card(job.entry.ID, job.entry.Credentials["environment"], r.project, page.Runs, page.Said())
			if err := link.ask(ctx, client, page, report, asked); err != nil {
				return err
			}
			if finished {
				if o, ok := codingEnd(ended[r.ID], card, page.Said()); ok {
					report.Ended = append(report.Ended, o)
				}
			}
		} else if !drawn || changed {
			card = r.Card(job.entry.ID, job.entry.Credentials["environment"], r.project, nil, "")
		}
		if !card.Valid() {
			continue
		}
		seen[r.ID], cards[r.ID] = r.Row, card
		report.Threads = append(report.Threads, card)
	}
	report.Open = slices.DeleteFunc(report.Open, func(in connector.CodingInput) bool { _, ok := cards[in.Thread]; return !ok })
	if n := len(report.Open); n > connector.CodingInputLimit {
		report.Open = report.Open[:connector.CodingInputLimit]
	}
	trimCodingEnds(report)
	link.rows, link.cards, link.questions = seen, cards, asked
	return nil
}

// ask adds what one thread waits for. T3 Code lists questions with their text
// and only counts approvals, so a thread has at most one here.
func (link *codingLink) ask(ctx context.Context, client *t3code.Client, page t3code.Page, report *connector.CodingReport, asked map[string][]agenttools.CodingQuestion) error {
	for _, request := range page.Questions {
		id := codingInput("q", page.ID, request)
		questions := link.questions[id]
		if questions == nil {
			var err error
			questions, err = client.Questions(ctx, page.ID, request)
			if errors.Is(err, t3code.ErrRequest) {
				continue // answered in the meantime
			}
			if err != nil {
				return err
			}
		}
		asked[id] = questions
		report.Open = append(report.Open, connector.CodingInput{ID: id, Thread: page.ID, Questions: questions})
	}
	if page.Pending > len(page.Questions) {
		report.Open = append(report.Open, connector.CodingInput{ID: codingInput("a", page.ID), Thread: page.ID})
	}
	return nil
}

// codingEnd describes a finished run for the usual review of new events. A run
// the owner stopped is no news, and one that goes on is not over.
func codingEnd(e t3code.Event, card agenttools.CodingThread, said string) (connector.Observation, bool) {
	if card.Active() || e.Outcome != "completed" && e.Outcome != "failed" || e.At.IsZero() {
		return connector.Observation{}, false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "T3 Code · %s · the coding thread “%s” ", card.Project, card.Title)
	if e.Outcome == "failed" {
		b.WriteString("stopped with an error.")
	} else {
		b.WriteString("finished its turn.")
	}
	if p := card.PullRequest; p != nil {
		fmt.Fprintf(&b, " Pull request #%d", p.Number)
		if p.State != "" {
			b.WriteString(" is " + p.State)
		}
		b.WriteByte('.')
	}
	// A question at the end matters more than how the message starts.
	if text := []rune(t3code.Text(said, 4000)); len(text) > 0 {
		b.WriteString("\nThe agent’s last message: ")
		if len(text) > 900 {
			b.WriteString(string(text[:300]) + " … " + string(text[len(text)-600:]))
		} else {
			b.WriteString(string(text))
		}
	}
	id := digest(card.Environment + "\x00" + card.ID + "\x00" + e.Run)
	return connector.Observation{ID: id, Resource: codingResource(card.ID), Version: id, At: e.At, Text: b.String()}, true
}

func codingResource(thread string) string {
	if id := "thread:" + thread; len(id) <= 160 {
		return id
	}
	return "thread:" + digest(thread)
}

func trimCodingEnds(r *connector.CodingReport) {
	slices.SortFunc(r.Ended, func(a, b connector.Observation) int { return a.At.Compare(b.At) })
	r.Ended = r.Ended[max(0, len(r.Ended)-connector.BatchLimit):]
	for len(r.Ended) > 0 && !(connector.Event{ID: "ended", Text: "ended", Items: r.Ended}).Valid() {
		slog.Warn("T3 Code sent more finished threads than one report holds, dropped the oldest")
		r.Ended = r.Ended[1:]
	}
}

func codingTarget(e settings.Entry) target {
	return target{ID: e.ID, Name: e.Name, Service: t3code.ID, URL: e.URL, Token: e.Token, Entry: e}
}

type codingReply struct {
	Threads  []agenttools.CodingThread `json:"threads"`
	Messages []codingMessage           `json:"messages,omitempty"`
	Before   int                       `json:"before,omitzero"`
	More     bool                      `json:"more,omitzero"`
}
type codingMessage struct {
	From string    `json:"from"`
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

func (c *Service) executeCoding(ctx context.Context, t target, p policy, q turn.ToolQuery) (string, error) {
	var args map[string]string
	if json.Unmarshal([]byte(q.Arguments), &args) != nil || args == nil {
		return "", turn.GatewayFailure("arguments")
	}
	c.mu.Lock()
	selection, err := c.codingSelection(t.Entry)
	c.mu.Unlock()
	if err != nil || !c.current(t, p.Rev) {
		return "", errDenied
	}
	client, err := t3code.New(t.Entry.URL, codingGrant(t.Entry).Token)
	if err != nil {
		return "", mcpclient.ErrSignIn
	}
	var out codingReply
	switch q.Tool {
	case agenttools.CodingList:
		out, err = listCoding(ctx, client, t.Entry, selection, args)
	case agenttools.CodingRead:
		out, err = readCoding(ctx, client, t.Entry, selection, args)
	default:
		return "", errDenied
	}
	switch {
	case errors.Is(err, t3code.ErrSignIn):
		return "", mcpclient.ErrSignIn
	case errors.Is(err, t3code.ErrUnavailable):
		return "", mcpclient.ErrUnavailable
	case errors.Is(err, t3code.ErrRequest):
		return encode(map[string]string{"state": "denied", "error": "T3 Code has no such thread in a shared project."})
	case err != nil:
		return "", err
	}
	if !c.current(t, p.Rev) {
		return "", errDenied
	}
	return encode(out)
}

func only(args map[string]string, names ...string) bool {
	for name, value := range args {
		if !slices.Contains(names, name) || len(value) > 200 {
			return false
		}
	}
	return true
}

func listCoding(ctx context.Context, client *t3code.Client, e settings.Entry, s codingSelection, args map[string]string) (codingReply, error) {
	if !only(args, "state", "project") {
		return codingReply{}, turn.GatewayFailure("arguments")
	}
	out := codingReply{Threads: []agenttools.CodingThread{}}
	type found struct {
		t3code.Row
		project string
	}
	var rows []found
	for id, title := range s.Projects {
		if want := args["project"]; want != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(want)) {
			continue
		}
		list, err := client.Threads(ctx, id, 25)
		if errors.Is(err, t3code.ErrRequest) {
			continue
		}
		if err != nil {
			return out, err
		}
		for _, r := range list {
			rows = append(rows, found{r, title})
		}
	}
	slices.SortFunc(rows, func(a, b found) int { return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(a.ID, b.ID)) })
	reads := 0
	for _, r := range rows {
		if want := args["state"]; want != "" && !r.Waiting && r.State() != want {
			continue
		}
		if len(out.Threads) == 12 {
			out.More = true
			break
		}
		var runs []t3code.Run
		said, head := "", r.Row
		// The list has no last words and doesn't say what a thread waits for.
		if r.Waiting || reads < 5 {
			reads++
			page, err := client.Read(ctx, r.ID, 0, 6, 1200)
			if errors.Is(err, t3code.ErrRequest) || err == nil && page.Project != r.Project {
				continue
			}
			if err != nil {
				return out, err
			}
			head = page.Row
			head.Blocked, head.Background, head.Pulls = r.Blocked, r.Background, r.Pulls
			runs, said = page.Runs, page.Said()
		}
		card := head.Card(e.ID, e.Credentials["environment"], r.project, runs, said)
		if card.Valid() && (args["state"] == "" || card.State == args["state"]) {
			out.Threads = append(out.Threads, card)
		}
	}
	return out, nil
}

func readCoding(ctx context.Context, client *t3code.Client, e settings.Entry, s codingSelection, args map[string]string) (codingReply, error) {
	before := 0
	if v := args["before"]; v != "" {
		if _, err := fmt.Sscanf(v, "%d", &before); err != nil || before < 1 {
			return codingReply{}, turn.GatewayFailure("arguments")
		}
	}
	if !only(args, "id", "before") || !t3code.ValidID(args["id"]) {
		return codingReply{}, turn.GatewayFailure("arguments")
	}
	page, err := client.Read(ctx, args["id"], before, 12, 2400)
	if err != nil {
		return codingReply{}, err
	}
	project := s.Projects[page.Project]
	if project == "" {
		return codingReply{}, t3code.ErrRequest
	}
	card := page.Card(e.ID, e.Credentials["environment"], project, page.Runs, page.Said())
	if !card.Valid() {
		return codingReply{}, t3code.ErrRequest
	}
	out := codingReply{Threads: []agenttools.CodingThread{card}}
	for _, m := range page.Messages {
		out.Messages = append(out.Messages, codingMessage{m.From, m.At, t3code.Text(m.Text, 2400)})
	}
	if page.Earlier != nil {
		out.Before = *page.Earlier
	}
	return out, nil
}

// beginCoding runs without locks. It contacts the address the owner entered.
func (c *Service) beginCoding(w http.ResponseWriter, r *http.Request, in change) {
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.Host != r.Host || origin.User != nil || !validOAuthScheme(origin) {
		w.WriteHeader(421)
		return
	}
	if t3code.Origin(in.bound.URL) == "" {
		w.WriteHeader(422)
		return
	}
	redirect := origin.Scheme + "://" + origin.Host + callbackFor(t3code.ID)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	id, ends, err := t3code.Register(ctx, in.bound.URL, redirect)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	file, err := settings.Read[settings.File](c.accountDir(t3code.ID), "config")
	if err != nil || file.Rev != in.Rev {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if c.pending == nil {
		c.pending = map[string]flow{}
	}
	for key, f := range c.pending {
		if time.Now().After(f.expires) {
			delete(c.pending, key)
		}
	}
	if len(c.pending) >= 16 {
		w.WriteHeader(429)
		return
	}
	state := rand.Text()
	f := flow{time.Now().Add(10 * time.Minute), oauth2.GenerateVerifier(), rand.Text(), in,
		oauth2.Config{ClientID: id, RedirectURL: redirect, Endpoint: oauth2.Endpoint{AuthURL: ends.Authorize, TokenURL: ends.Token, AuthStyle: oauth2.AuthStyleInParams}}}
	c.pending[state] = f
	http.SetCookie(w, &http.Cookie{Name: "wb_link", Value: f.cookie, Path: callbackFor(t3code.ID), MaxAge: 600, HttpOnly: true, Secure: origin.Scheme == "https", SameSite: http.SameSiteLaxMode})
	link := f.client.AuthCodeURL(state, oauth2.S256ChallengeOption(f.verifier), oauth2.SetAuthURLParam("resource", ends.Resource))
	_ = json.MarshalWrite(w, map[string]string{"url": link})
}

// finishCoding returns the result the browser shows.
func (c *Service) finishCoding(ctx context.Context, f flow, code string) string {
	in := f.request
	origin := t3code.Origin(in.bound.URL)
	grant, err := t3code.Exchange(ctx, t3code.Endpoints{Token: f.client.Endpoint.TokenURL, Resource: origin + "/mcp"}, f.client.ClientID, f.client.RedirectURL, code, f.verifier)
	if errors.Is(err, t3code.ErrAccess) {
		return "access"
	}
	if err != nil {
		return "failed"
	}
	drop := func() string {
		t3code.Revoke(ctx, origin, grant.Token)
		return "failed"
	}
	client, err := t3code.New(origin, grant.Token)
	if err != nil {
		return drop()
	}
	server, err := client.Server(ctx)
	if err != nil || !t3code.ValidID(server.ID) || len(server.ID) > 100 {
		return drop()
	}
	raw, _ := json.Marshal(grant)
	in.bound.Token = string(raw)
	in.bound.Credentials = map[string]string{"environment": server.ID}
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if settings.Definition(t3code.ID).Revision() != in.FormRev || c.apply(ctx, in) != nil {
		return drop()
	}
	return "linked"
}

// checkCodingAccount keeps one entry per computer and, for an edit without a
// new sign-in, what is known about it.
func checkCodingAccount(entry *settings.Entry, previous []settings.Entry) error {
	for _, old := range previous {
		if old.ID == entry.ID {
			if entry.Token == "" {
				entry.Credentials = old.Credentials
			}
			continue
		}
		if entry.Token != "" && entry.Credentials["environment"] == old.Credentials["environment"] {
			return settings.ErrConflict
		}
	}
	return nil
}

type codingRequest struct {
	Action   string   `json:"action"`
	ID       string   `json:"id"`
	Rev      string   `json:"rev,omitempty"`
	Projects []string `json:"projects,omitempty"`
}
type codingPage struct {
	Rev      string           `json:"rev"`
	Projects []string         `json:"projects"`
	Choices  []t3code.Project `json:"choices,omitempty"`
	Expires  *time.Time       `json:"expires,omitempty"`
}

func (s codingSelection) page() codingPage {
	ids := make([]string, 0, len(s.Projects))
	for id := range s.Projects {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return codingPage{Rev: s.Rev, Projects: ids}
}

// Only the signed-in owner reaches this route. It is the one place that lists
// projects outside the selection.
func (c *Service) codingRoute(w http.ResponseWriter, r *http.Request) {
	var in codingRequest
	if r.Header.Get("Content-Type") != "application/json" || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 64<<10), &in, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return
	}
	if in.Action != "list" && in.Action != "save" {
		w.WriteHeader(400)
		return
	}
	c.mu.Lock()
	e, err := c.codingEntry(in.ID)
	var s codingSelection
	if err == nil {
		s, err = c.codingSelection(e)
	}
	c.mu.Unlock()
	if err != nil {
		w.WriteHeader(404)
		return
	}
	if in.Action == "save" && (in.Rev != s.Rev || len(in.Projects) > t3code.ProjectLimit) {
		w.WriteHeader(409)
		return
	}
	grant := codingGrant(e)
	client, err := t3code.New(e.URL, grant.Token)
	if err != nil {
		w.WriteHeader(http.StatusFailedDependency)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	choices, err := client.Projects(ctx)
	if errors.Is(err, t3code.ErrSignIn) {
		w.WriteHeader(http.StatusFailedDependency)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if in.Action == "save" {
		// The titles come from T3 Code, never from the browser.
		next := map[string]string{}
		for _, id := range in.Projects {
			i := slices.IndexFunc(choices, func(p t3code.Project) bool { return p.ID == id })
			if i < 0 || choices[i].Title == "" {
				w.WriteHeader(422)
				return
			}
			next[id] = choices[i].Title
		}
		s, err = c.saveCoding(in, e, next)
		if errors.Is(err, settings.ErrConflict) {
			w.WriteHeader(409)
			return
		}
		if err != nil {
			w.WriteHeader(503)
			return
		}
	}
	page := s.page()
	page.Choices = choices
	if !grant.Expires.IsZero() {
		page.Expires = &grant.Expires
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, page)
}

func (c *Service) saveCoding(in codingRequest, seen settings.Entry, projects map[string]string) (codingSelection, error) {
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, err := c.codingEntry(in.ID)
	if err != nil || e.GrantID != seen.GrantID {
		return codingSelection{}, settings.ErrConflict
	}
	old, err := c.codingSelection(e)
	if err != nil {
		return codingSelection{}, err
	}
	if old.Rev != in.Rev {
		return codingSelection{}, settings.ErrConflict
	}
	next := codingSelection{Rev: rand.Text(), Environment: e.Credentials["environment"], Projects: projects}
	if err := settings.Save(c.policyDir(), "coding-"+e.ID, next); err != nil {
		return codingSelection{}, err
	}
	// The next look tells the worker what is still shared, and the worker
	// forgets the rest. Until then no delivery with the old projects passes.
	c.wakeCoding()
	c.reviewChanged()
	return next, nil
}

// Caller holds both locks.
func (c *Service) forgetCoding(old settings.Entry, removed bool) error {
	if g := codingGrant(old); g.Token != "" {
		c.codingEnded = append(c.codingEnded, codingSession{old.URL, g.Token})
	}
	c.wakeCoding()
	if !removed {
		return nil
	}
	delete(c.codingLinks, old.ID)
	for _, name := range []string{"coding-", "coding-cursor-"} {
		if err := settings.Save(c.policyDir(), name+old.ID, struct{}{}); err != nil {
			return err
		}
	}
	return nil
}
