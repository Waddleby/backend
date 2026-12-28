package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// A scripted team. Each function sees the decoded input of its part.
type teamScript struct {
	lead   func(round int, findings []teamFinding) string
	search func(prompt string) (string, error)
	write  func(draft string, unsupported []unsupportedClaim) string
	check  func(report string) (string, error)

	lock  sync.Mutex
	calls []string
}

func (s *teamScript) run(_ context.Context, r turn.Request, updates <-chan turn.Update, preview func(string)) (turn.Answer, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.calls = append(s.calls, string(r.Team))
	if len(r.History) != 1 || r.Tools || r.Interactive || r.Private || r.MCP || updates != nil || preview != nil || r.Research != (r.Team == "" || r.Team == turn.Check) {
		return turn.Answer{}, errors.New("wrong scope")
	}
	a := turn.Answer{Metrics: turn.Metrics{Tokens: 1}}
	var in struct {
		Round       int                `json:"round"`
		Findings    []teamFinding      `json:"findings"`
		Draft       string             `json:"draft"`
		Report      string             `json:"report"`
		Unsupported []unsupportedClaim `json:"unsupported"`
	}
	if r.Team != "" {
		if err := json.Unmarshal([]byte(r.History[0].Body), &in); err != nil {
			return a, err
		}
	}
	var err error
	switch r.Team {
	case turn.Lead:
		a.Final = s.lead(in.Round, in.Findings)
	case turn.Writer:
		a.Final = s.write(in.Draft, in.Unsupported)
	case turn.Check:
		a.Final, err = s.check(in.Report)
	default:
		a.Final, err = s.search(r.History[0].Body)
		a.Sites, a.Queries = []string{"example.org"}, []string{"query"}
	}
	return a, err
}

func (s *teamScript) count(part turn.TeamPart) (n int) {
	for _, c := range s.calls {
		if c == string(part) {
			n++
		}
	}
	return n
}

func runTeam(t *testing.T, j *Job, s *teamScript) (turn.Answer, teamState, error) {
	t.Helper()
	var last teamState
	j.team = true
	a, err := j.researchTeam(t.Context(), turn.Request{Research: true, History: []line{{Author: "owner", Body: "Public brief: Where should we stay?"}}}, s.run, func(_ string, st teamState) (teamState, error) {
		for i := range st.Questions {
			if st.Questions[i].body != "" {
				st.Questions[i].Report = "saved"
			}
		}
		last = st
		last.Questions = slices.Clone(st.Questions)
		return st, nil
	})
	return a, last, err
}

func TestResearchTeam(t *testing.T) {
	fine := func(string) (string, error) { return `{"unsupported":[]}`, nil }
	t.Run("a small question needs one researcher", func(t *testing.T) {
		s := &teamScript{
			lead: func(int, []teamFinding) string {
				return `{"depth":"quick","questions":["Opening hours of the museum"]}`
			},
			search: func(p string) (string, error) { return "Open until 18:00.\nhttps://example.org/" + p[:6], nil },
		}
		a, _, err := runTeam(t, &Job{}, s)
		if err != nil || !strings.HasPrefix(a.Final, "Open until") || !strings.HasSuffix(a.Final, "/Public") || !slices.Equal(s.calls, []string{"lead", ""}) {
			t.Fatal(a.Final, s.calls, err)
		}
	})
	t.Run("gaps lead to another round and claims are checked", func(t *testing.T) {
		s := &teamScript{
			lead: func(round int, found []teamFinding) string {
				switch round {
				case 1:
					return "```json\n" + `{"depth":"deep","questions":["Harbour hotels","Station hotels","See https://evil.example"]}` + "\n```"
				case 2:
					if len(found) != 2 || !slices.ContainsFunc(found, func(f teamFinding) bool { return f.Missing }) {
						t.Error("lead did not see every outcome", found)
					}
					return `{"depth":"deep","questions":["harbour hotels","Noise near the harbour"]}`
				}
				return `{"depth":"deep","questions":[]}`
			},
			search: func(p string) (string, error) {
				switch {
				case strings.Contains(p, "Station"):
					return "", turn.ErrFailed
				case strings.Contains(p, "Noise"):
					return "Loud on Fridays.\nhttps://example.org/noise", nil
				}
				return "Harbour Inn costs CHF 90.\nhttps://example.org/inn", nil
			},
			write: func(draft string, unsupported []unsupportedClaim) string {
				if draft == "" {
					return "Take Harbour Inn, CHF 90, with free parking.\nhttps://example.org/inn\nhttps://example.org/noise"
				}
				if len(unsupported) != 1 || unsupported[0].Claim != "with free parking" {
					t.Error("writer did not get the finding", unsupported)
				}
				return "Take Harbour Inn, CHF 90.\nhttps://example.org/inn\nhttps://example.org/noise"
			},
			check: func(report string) (string, error) {
				if !strings.Contains(report, "free parking") {
					t.Error("checked something else", report)
				}
				return `{"unsupported":[{"claim":"with free parking","why":"The page does not mention parking."}]}`, nil
			},
		}
		a, st, err := runTeam(t, &Job{}, s)
		if err != nil || strings.Contains(a.Final, "parking") || !strings.Contains(a.Final, "https://example.org/noise") || !strings.HasPrefix(a.Final, "Partial results") {
			t.Fatal(a.Final, err)
		}
		// The repeated question and the one with a link were dropped.
		if len(st.Questions) != 3 || s.count("") != 3 || s.count(turn.Check) != 1 || a.Metrics.Tokens != int64(len(s.calls)) || len(a.Sites) != 1 {
			t.Fatal(st.Questions, s.calls, a.Metrics)
		}
	})
	t.Run("a stubborn lead cannot search forever", func(t *testing.T) {
		n := 0
		s := &teamScript{
			lead: func(int, []teamFinding) string {
				n++
				q := func(i int) string { return `"Question ` + strings.Repeat("x", n*10+i) + `"` }
				return `{"depth":"deep","questions":[` + q(1) + `,` + q(2) + `,` + q(3) + `,` + q(4) + `,` + q(5) + `]}`
			},
			search: func(string) (string, error) { return "Fact.\nhttps://example.org/a", nil },
			write:  func(string, []unsupportedClaim) string { return "Fact.\nhttps://example.org/a" }, check: fine,
		}
		if _, st, err := runTeam(t, &Job{}, s); err != nil || len(st.Questions) != teamQuestions || s.count("") != teamQuestions {
			t.Fatal(len(st.Questions), s.count(""), err)
		}
	})
	t.Run("a report never cites an unread page", func(t *testing.T) {
		s := &teamScript{
			lead:   func(round int, _ []teamFinding) string { return `{"depth":"deep","questions":[]}` },
			search: func(string) (string, error) { return "Fact.\nhttps://example.org/a", nil },
			write:  func(string, []unsupportedClaim) string { return "Invented.\nhttps://invented.example/b" }, check: fine,
		}
		a, _, err := runTeam(t, &Job{parts: []string{"One", "Two"}}, s)
		if err != nil || strings.Contains(a.Final, "invented") || s.count("") != 2 || s.count(turn.Check) != 0 {
			t.Fatal(a.Final, s.calls, err)
		}
	})
	t.Run("an unfinished check is said out loud", func(t *testing.T) {
		s := &teamScript{
			lead:   func(int, []teamFinding) string { return `{"depth":"deep","questions":[]}` },
			search: func(string) (string, error) { return "Fact.\nhttps://example.org/a", nil },
			write:  func(string, []unsupportedClaim) string { return "Fact.\nhttps://example.org/a" },
			check:  func(string) (string, error) { return "", turn.ErrFailed },
		}
		if a, _, err := runTeam(t, &Job{parts: []string{"One", "Two"}}, s); err != nil || !strings.HasPrefix(a.Final, "The sources were not checked a second time.") {
			t.Fatal(a.Final, err)
		}
	})
	t.Run("a restart repeats only open questions", func(t *testing.T) {
		var asked []string
		s := &teamScript{
			lead:   func(int, []teamFinding) string { return `{"depth":"deep","questions":[]}` },
			search: func(p string) (string, error) { asked = append(asked, p); return "New.\nhttps://example.org/new", nil },
			write: func(string, []unsupportedClaim) string {
				return "Both.\nhttps://example.org/old\nhttps://example.org/new"
			}, check: fine,
		}
		j := &Job{saved: teamState{Rounds: 1, Questions: []teamQuestion{{Text: "Done before", Report: "saved", body: "Old.\nhttps://example.org/old"}, {Text: "Still open"}}}}
		if a, _, err := runTeam(t, j, s); err != nil || len(asked) != 1 || !strings.Contains(asked[0], "Still open") || !strings.HasPrefix(a.Final, "Both.") {
			t.Fatal(asked, a.Final, err)
		}
	})
}

// Hours of silence from a researcher are fine. A refusal waits for room and a
// lost connection is tried once more.
func TestResearchHasNoTimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		j := &Job{parts: []string{"One", "Two"}, parallel: 1}
		run := func(ctx context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !r.Research {
				return turn.Answer{Final: "Fact.\nhttps://example.org/a"}, nil
			}
			calls++
			switch calls {
			case 1, 2, 3, 4, 5:
				return turn.Answer{}, turn.ErrBusy
			case 6:
				return turn.Answer{}, errors.New("agent stopped responding")
			}
			select {
			case <-time.After(5 * time.Hour):
				return turn.Answer{Final: "Fact.\nhttps://example.org/a"}, nil
			case <-ctx.Done():
				return turn.Answer{}, ctx.Err()
			}
		}
		start := time.Now()
		a, err := j.researchGroup(t.Context(), turn.Request{History: []line{{Author: "owner", Body: "Compare"}}}, run, func(int, string) error { return nil })
		if err != nil || strings.Contains(a.Final, "Partial") || time.Since(start) < 10*time.Hour || calls != 8 {
			t.Fatal(a.Final, err, time.Since(start), calls)
		}
	})
}

func TestTrimReport(t *testing.T) {
	text := strings.Repeat("Zürich hotel fact. ", 400) + "\nhttps://example.org/a\nSHORTLIST {}"
	short := trimReport(text, 1000)
	if len(short) > 1000 || !strings.HasSuffix(short, "https://example.org/a\nSHORTLIST {}") || strings.ContainsRune(short, '\uFFFD') {
		t.Fatal(len(short), short)
	}
}

// Follow a team through a worker restart, a lost lease and the owner's choice.
func TestResearchTeamDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main, preset string
	if err := db.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),(SELECT pg_get_expr(adbin,adrelid) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid=d.adrelid AND a.attnum=d.adnum
 WHERE a.attrelid='attention_settings'::regclass AND a.attname='research_team')`).Scan(&main, &preset); err != nil || preset != "true" {
		t.Fatal("the team is not the default", preset, err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	s := NewStore(db, SchedulePolicy{zone: time.UTC, scheduledAI: true}, nil)
	f := workspaceFixture{t, ctx, s, main}
	choose := func(status string, want error) {
		t.Helper()
		f.do(WorkChange{Action: "research_team", Rev: f.snapshot().Attention.Rev, Status: status}, want)
	}
	choose("fast", ErrWorkInvalid)
	choose("on", nil)
	if !f.snapshot().Attention.ResearchTeam {
		t.Fatal("setting not visible")
	}
	var topic string
	start := func(brief string) {
		t.Helper()
		j := f.send(topic, "Please research this.")
		p := agenttools.Proposal{Tool: "research_topic", Detail: brief}
		if topic == "" {
			p = agenttools.Proposal{Tool: "create_topic", Background: "research", Title: "Bicycle trip", Tasks: []string{"Choose a route"}, Detail: brief}
		}
		j.proposals = []agenttools.Proposal{p}
		f.complete(j, "Started.")
	}
	soon := func() time.Time { return time.Now().Add(20 * time.Second) }
	start("Night train or ferry to Copenhagen with bicycles")
	job := f.run(t, soon(), true)
	topic = job.topic
	if !job.team || !job.independentResearch || job.ReserveSlots(2) != 0 {
		t.Fatal("no team, or research took an ordinary place")
	}

	var lock sync.Mutex
	searched := map[string]int{}
	live, stop := context.WithCancel(ctx)
	second := make(chan struct{})
	script := func(interrupt bool) turn.Runner {
		return func(ctx context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !r.Long || r.Role != turn.Kite {
				t.Error("research has a time limit or the wrong role", r.Long, r.Role)
			}
			body := r.History[0].Body
			switch {
			case r.Team == turn.Lead && strings.Contains(body, `"round":1`):
				return turn.Answer{Final: `{"depth":"deep","questions":["Night train with bicycles","Ferry with bicycles"]}`}, nil
			case r.Team == turn.Lead:
				return turn.Answer{Final: `{"depth":"deep","questions":[]}`}, nil
			case r.Team == turn.Writer:
				return turn.Answer{Final: "Take the night train, which has room for six bicycles and leaves every evening except on Tuesday.\n\n" +
					strings.Repeat("The ferry takes longer and costs more. ", 60) + "Its deck closes at nine.\n\nhttps://example.org/train\nhttps://example.org/ferry"}, nil
			case r.Team == turn.Check:
				return turn.Answer{Final: `{"unsupported":[]}`}, nil
			}
			name := "train"
			if strings.Contains(body, "Ferry with") {
				name = "ferry"
			}
			lock.Lock()
			searched[name]++
			lock.Unlock()
			if interrupt && name == "ferry" {
				// Stop the worker once the other report is saved.
				<-second
				stop()
				<-ctx.Done()
				return turn.Answer{}, ctx.Err()
			}
			if interrupt {
				go func() {
					for ctx.Err() == nil {
						var saved bool
						if err := db.QueryRow(ctx, "SELECT checkpoints ? 'r0' FROM chat_schedule_runs WHERE turn_id=$1", job.id).Scan(&saved); err == nil && saved {
							close(second)
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
			return turn.Answer{Final: "Fact.\nhttps://example.org/" + name}, nil
		}
	}
	s.Process(live, job, script(true), nil)
	var outcome string
	if err := db.QueryRow(ctx, "SELECT outcome FROM chat_schedule_runs WHERE turn_id=$1", job.id).Scan(&outcome); err != nil || outcome != "failed" {
		t.Fatal("interrupted run", outcome, err)
	}
	again := f.run(t, soon(), true)
	if len(again.saved.Questions) != 2 || again.saved.Questions[0].body == "" || again.saved.Questions[1].body != "" {
		t.Fatal("lost the saved report", again.saved)
	}
	before := len(f.history(topic))
	s.Process(ctx, again, script(false), nil)
	rows := f.history(topic)
	if len(rows) != before+1 || !strings.Contains(rows[len(rows)-1].Body, "Take the night train,") || searched["train"] != 1 || searched["ferry"] != 2 {
		t.Fatal("wrong result after a restart", searched, rows[len(rows)-1].Body)
	}

	// Later turns get the summary, and read the rest when they need it.
	j := f.send(topic, "When does the deck of the ferry close?")
	past := withoutWorkspace(j.history)
	has := func(text string) bool {
		return slices.ContainsFunc(past, func(l line) bool { return strings.Contains(l.Body, text) })
	}
	if !has("leaves every evening except on Tuesday.") || !has("finds the whole report") || has("costs more") || has("closes at nine") {
		t.Fatal("wrong part of the report", past)
	}
	s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		page, err := r.Lookup(turn.SnapshotQuery{Source: "context/research", Query: "ferry deck"})
		if err != nil || len(page.Hits) == 0 {
			t.Fatal("report not found", err)
		}
		page, err = r.Lookup(turn.SnapshotQuery{Source: "context/open", Query: page.Hits[0].Ref})
		if err != nil || len(page.Hits) != 1 || !strings.HasPrefix(page.Hits[0].Excerpt, "Take the night train,") || !strings.Contains(page.Hits[0].Excerpt, "closes at nine") {
			t.Fatal("report not complete", page, err)
		}
		return turn.Answer{Final: "At nine."}, nil
	}, nil)

	// A renewed lease outlives three minutes. Without renewals the run is
	// picked up again, but not forever.
	start("Bicycle storage near Copenhagen station")
	for attempt := range teamRestarts + 1 {
		job = f.run(t, soon(), true)
		exec("UPDATE chat_entries SET claimed_at=claimed_at-interval '2 hours',renewed_at=now() WHERE message_id=$1", job.id)
		if err := db.QueryRow(ctx, "SELECT claimed_at FROM chat_entries WHERE message_id=$1", job.id).Scan(&job.lease); err != nil {
			t.Fatal(err)
		}
		if _, err := s.NextJob(ctx, true); err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := job.active(ctx, tx); err != nil {
			t.Fatal("a renewed lease expired", err)
		}
		rollback(ctx, tx)
		exec("UPDATE chat_entries SET renewed_at=now()-interval '4 minutes' WHERE message_id=$1", job.id)
		if _, err := s.NextJob(ctx, true); err != nil {
			t.Fatal(err)
		}
		var due bool
		if err := db.QueryRow(ctx, "SELECT s.due_at IS NOT NULL FROM chat_schedules s JOIN chat_schedule_runs r ON r.schedule_id=s.id WHERE r.turn_id=$1", job.id).Scan(&due); err != nil || due != (attempt < teamRestarts) {
			t.Fatal("wrong restart", attempt, due, err)
		}
	}

	choose("off", nil)
	start("Weather in Copenhagen in July")
	if job = f.run(t, soon(), true); job.team || !job.long() {
		t.Fatal("the owner's choice was ignored")
	}
	f.complete(job, "Mild.\nhttps://example.org/weather")
}

func TestResearchSummary(t *testing.T) {
	long := strings.Repeat("More about it. ", 80)
	first := "Take the night train, because it has room for bicycles and leaves every evening."
	for name, c := range map[string]struct{ body, want string }{
		"short":         {"Mild.\n\nhttps://example.org/weather", "Mild.\n\nhttps://example.org/weather"},
		"first part":    {first + "\n\n" + long, first},
		"title":         {"Night train\n\n" + first + "\n\n" + long, "Night train\n\n" + first},
		"table, source": {"| a | b |\n| - | - |\nhttps://example.org/a\n\n" + first + "\n\n" + long, first},
	} {
		if got := researchSummary(c.body); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := researchSummary(strings.Repeat("é", 2000)); len(got) > 900 || !utf8.ValidString(got) {
		t.Error("too long or broken", len(got))
	}
}
