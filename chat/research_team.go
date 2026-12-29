package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

// A research team has no time limit, so these bound its cost instead.
const (
	teamRounds    = 4
	teamQuestions = 10
	teamReport    = 5500
	// Automatic restarts after the worker went away, per question and day.
	teamRestarts = 3
)

type teamQuestion struct {
	Text string `json:"text"`
	// Report is a content key. An empty one has not finished or found nothing.
	Report string `json:"report,omitempty"`
	Failed bool   `json:"failed,omitzero"`
	body   string
}

func (q teamQuestion) open() bool { return q.Report == "" && !q.Failed }

// teamState is saved after every step. A restarted run continues from it.
type teamState struct {
	Questions []teamQuestion `json:"questions"`
	// Quick gives the original brief to one researcher.
	Quick   bool `json:"quick,omitzero"`
	Rounds  int  `json:"rounds"`
	Settled bool `json:"settled,omitzero"`
}

type teamFinding struct {
	Question string `json:"question"`
	Report   string `json:"report,omitempty"`
	Missing  bool   `json:"missing,omitzero"`
}

type unsupportedClaim struct {
	Claim string `json:"claim"`
	Why   string `json:"why"`
}

func (st teamState) findings() []teamFinding {
	var out []teamFinding
	for _, q := range st.Questions {
		f := teamFinding{Question: q.Text, Report: q.body, Missing: q.Failed}
		if !q.open() {
			out = append(out, f)
		}
	}
	return out
}

func (st teamState) open() []int {
	var out []int
	for i, q := range st.Questions {
		if q.open() {
			out = append(out, i)
		}
	}
	return out
}

// long reports work without a time limit. A recurring price or availability
// check is a quick look and keeps its limit.
func (j *Job) long() bool { return j.research && j.monitor == nil && j.priceCheck == nil }

// grouped work consists of several calls. None of them is the final answer.
func (j *Job) grouped() bool { return len(j.parts) > 0 || j.team }

// SetResearchLanes adds room for research beside the ordinary capacity, so a
// long run never keeps a conversation or an update waiting.
func (s *Store) SetResearchLanes(n int) { s.lanes = make(chan struct{}, max(1, n)) }

// lane waits for a free research place. Waiting costs nothing.
func (s *Store) lane(run turn.Runner) turn.Runner {
	return func(ctx context.Context, r turn.Request, updates <-chan turn.Update, preview func(string)) (turn.Answer, error) {
		if s.lanes != nil {
			select {
			case s.lanes <- struct{}{}:
				defer func() { <-s.lanes }()
			case <-ctx.Done():
				return turn.Answer{}, ctx.Err()
			}
		}
		r.Long = true
		return run(ctx, r, updates, preview)
	}
}

// researchTeam answers one public brief. Every caller gets the same kind
// of result as from a single researcher.
func (j *Job) researchTeam(ctx context.Context, r turn.Request, run turn.Runner, save func(string, teamState) (teamState, error)) (turn.Answer, error) {
	var total turn.Answer
	var lock sync.Mutex
	call := func(r turn.Request) (turn.Answer, error) {
		a, err := researchCall(ctx, run, r)
		lock.Lock()
		defer lock.Unlock()
		addUsage(&total.Metrics, a.Metrics)
		for _, q := range a.Queries {
			turn.AddQuery(&total.Queries, q)
		}
		for _, host := range a.Sites {
			turn.AddSite(&total.Sites, host)
		}
		return a, err
	}
	brief := r.History[0].Body
	ask := func(part turn.TeamPart, input any) (string, error) {
		data, err := json.Marshal(input, json.Deterministic(true))
		if err != nil {
			return "", err
		}
		a, err := call(turn.Request{Team: part, History: []line{{Author: "owner", Body: string(data)}}})
		return strings.TrimSpace(agenttools.Untracked(a.Final)), err
	}

	st := j.saved
	if len(st.Questions) == 0 {
		for _, part := range j.parts {
			st.Questions = append(st.Questions, teamQuestion{Text: part})
		}
	}
	for !st.Settled {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		if len(st.open()) == 0 {
			if st.Rounds >= teamRounds || st.Quick || len(st.Questions) >= teamQuestions {
				st.Settled = true
				break
			}
			raw, err := ask(turn.Lead, map[string]any{"brief": brief, "round": st.Rounds + 1, "questionsLeft": min(4, teamQuestions-len(st.Questions)), "findings": st.findings()})
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			quick, questions := teamPlan(raw, st)
			switch {
			case err != nil && len(st.Questions) == 0, len(questions) == 0 && len(st.Questions) == 0:
				// Without a plan one researcher takes the whole brief.
				st.Quick = true
				st.Questions = []teamQuestion{{Text: brief}}
			case len(questions) == 0:
				st.Settled = true
			default:
				st.Quick = quick && len(st.Questions) == 0 && len(questions) == 1
				for _, q := range questions {
					st.Questions = append(st.Questions, teamQuestion{Text: q})
				}
			}
			st.Rounds++
			if st, err = save("", st); err != nil {
				return total, err
			}
			continue
		}
		var group sync.WaitGroup
		var failure error
		texts, quick, open := slices.Clone(st.Questions), st.Quick, st.open()
		for _, i := range open {
			prompt, limit := brief, 16000
			if !quick {
				limit = teamReport
				prompt = "Public research brief: " + texts[i].Text + j.limits.publicScope() + "\nThis is one part of a larger question. Answer only this part. Keep the report under 5000 characters, including sources."
			}
			group.Go(func() {
				a, err := call(turn.Request{Research: true, Browser: r.Browser, Ask: r.Ask, Visit: r.Visit, Search: r.Search, History: []line{{Author: "owner", Body: prompt}}})
				if ctx.Err() != nil {
					return
				}
				text := strings.TrimSpace(agenttools.Untracked(a.Final))
				lock.Lock()
				defer lock.Unlock()
				q := &st.Questions[i]
				if err != nil || text == "" || len(a.Proposals) > 0 {
					q.Failed = true
				} else {
					q.body = trimReport(text, limit)
				}
				next, err := save(strconv.Itoa(i), st)
				if err != nil {
					failure = err
					return
				}
				st = next
			})
		}
		group.Wait()
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		if failure != nil {
			return total, failure
		}
	}

	// Structured choices travel beside the text, exactly as in a single report.
	var reports []string
	missing := 0
	for i := range st.Questions {
		q := &st.Questions[i]
		if q.body == "" {
			missing++
			continue
		}
		if st.Quick {
			total.Final = q.body
			return total, nil
		}
		text, c := splitComparison(q.body)
		q.body = strings.TrimSpace(text)
		if q.body == "NO_UPDATE" {
			q.body = "Nothing useful found."
			continue
		}
		j.comparisons = appendComparison(j.comparisons, c)
		reports = append(reports, q.body)
	}
	if len(reports) == 0 {
		if missing > 0 {
			return total, errors.New("research unavailable")
		}
		total.Final = "NO_UPDATE"
		return total, nil
	}
	sources := strings.Join(reports, "\n\n")
	input := map[string]any{"brief": brief, "findings": st.findings()}
	draft, err := ask(turn.Writer, input)
	if ctx.Err() != nil {
		return total, ctx.Err()
	}
	note := ""
	report, unknown := sourcedReport(draft, sources)
	if err == nil && report == "" {
		// The writer gets one chance to name only what the searches returned.
		input["draft"], input["unknown"] = draft, append([]string{}, unknown...)
		draft, err = ask(turn.Writer, input)
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		report, _ = sourcedReport(draft, sources)
		delete(input, "unknown")
	}
	if draft = report; err != nil || draft == "" {
		// The notes can fill many screens, so they go into the document.
		j.notes = sources
		total.Final = "The searches are done, but I couldn’t write a report that names only the pages they found. The notes of all searches are attached. Their sources were not checked a second time."
	} else {
		total.Final = draft
		// A separate reader opens the cited pages. Whoever wrote the report
		// would be too easily convinced by it.
		found, checked := j.checkSources(call, r, brief, draft)
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		if !checked {
			note = "The sources were not checked a second time.\n\n"
		} else if len(found) > 0 {
			input["draft"], input["unsupported"] = draft, found
			fixed, err := ask(turn.Writer, input)
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			if fixed, _ = sourcedReport(fixed, sources); err == nil && fixed != "" && fixed != draft {
				total.Final = fixed
			} else {
				note = "A second check could not confirm these points:\n"
				for _, c := range found {
					note += "- " + c.Claim + "\n"
				}
				note += "\n"
			}
		}
	}
	if missing > 0 {
		note = "Partial results. Some checks could not finish.\n\n" + note
	}
	total.Final = note + total.Final
	return total, nil
}

func (j *Job) checkSources(call func(turn.Request) (turn.Answer, error), r turn.Request, brief, draft string) ([]unsupportedClaim, bool) {
	data, err := json.Marshal(map[string]string{"brief": brief, "report": draft}, json.Deterministic(true))
	if err != nil {
		return nil, false
	}
	a, err := call(turn.Request{Team: turn.Check, Research: true, Browser: r.Browser, Ask: r.Ask, Visit: r.Visit, Search: r.Search, History: []line{{Author: "owner", Body: string(data)}}})
	if err != nil {
		return nil, false
	}
	var out struct {
		Unsupported []unsupportedClaim `json:"unsupported"`
	}
	if json.Unmarshal([]byte(jsonText(a.Final)), &out) != nil || out.Unsupported == nil {
		return nil, false
	}
	var found []unsupportedClaim
	for _, c := range out.Unsupported[:min(10, len(out.Unsupported))] {
		c.Claim = strings.Join(strings.Fields(c.Claim), " ")
		if agenttools.Text(c.Claim, 600) {
			found = append(found, unsupportedClaim{c.Claim, strings.Join(strings.Fields(c.Why), " ")})
		}
	}
	return found, true
}

// jsonText accepts an object that a model wrapped in a code fence.
func jsonText(s string) string {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "```"); ok {
		_, rest, _ = strings.Cut(rest, "\n")
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "```"))
	}
	return s
}

// teamPlan reads the lead's next questions. Findings come from the web, so a
// question that carries an address or link is dropped.
func teamPlan(raw string, st teamState) (quick bool, questions []string) {
	var plan struct {
		Depth     string   `json:"depth"`
		Questions []string `json:"questions"`
	}
	if json.Unmarshal([]byte(jsonText(raw)), &plan) != nil {
		return false, nil
	}
	for _, q := range plan.Questions {
		q = strings.Join(strings.Fields(q), " ")
		known := func(v teamQuestion) bool { return strings.EqualFold(v.Text, q) }
		if !agenttools.Text(q, 400) || strings.ContainsAny(q, "@{}") || strings.Contains(q, "://") || slices.ContainsFunc(st.Questions, known) || slices.ContainsFunc(questions, func(v string) bool { return strings.EqualFold(v, q) }) {
			continue
		}
		if questions = append(questions, q); len(questions) == min(4, teamQuestions-len(st.Questions)) {
			break
		}
	}
	return plan.Depth == "quick", questions
}

// trimReport shortens a long report but keeps its sources and choices, which
// come at the end.
func trimReport(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	var tail []string
	size := 0
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "https://") || strings.HasPrefix(line, "SHORTLIST ") {
			tail = append(tail, line)
			size += len(line) + 1
		}
	}
	head := text[:max(0, min(len(text), limit-size-8))]
	for !utf8.ValidString(head) {
		head = head[:len(head)-1]
	}
	if at := strings.LastIndexByte(head, '\n'); at > len(head)/2 {
		head = head[:at]
	}
	return strings.TrimSpace(head) + "\n[…]\n" + strings.Join(tail, "\n")
}

// saveTeam stores the plan, and the report with this index if there is one.
func (s *Store) saveTeam(ctx context.Context, j *Job, index string, st teamState) (teamState, error) {
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		keys := map[string]string{}
		requested := false
		if index != "" {
			i, err := strconv.Atoi(index)
			if err != nil {
				return false, err
			}
			// Clients count the parts that the request named.
			requested = i < len(j.parts)
			if q := &st.Questions[i]; q.body != "" {
				if q.Report, err = content.Document.Put(ctx, tx, []byte(q.body)); err != nil {
					return false, err
				}
				keys["r"+index] = q.Report
			}
		}
		data, err := json.Marshal(st, json.Deterministic(true))
		if err != nil {
			return false, err
		}
		if keys["team"], err = content.Document.Put(ctx, tx, data); err != nil {
			return false, err
		}
		tag, err := tx.Exec(ctx, `UPDATE chat_schedule_runs SET checkpoints=checkpoints||$2::jsonb,finished_parts=finished_parts+CASE WHEN $3 THEN 1 ELSE 0 END
 WHERE turn_id=$1 AND outcome='running' AND EXISTS(SELECT FROM chat_entries WHERE message_id=$1 AND state='running' AND claimed_at=$4)`, j.id, keys, requested, j.lease)
		if err == nil && tag.RowsAffected() != 1 {
			return false, ErrWorkChanged
		}
		return err == nil, err
	})
	return st, err
}

// resumeTeam continues a run that failed or lost its worker within a day, if
// the brief and the owner's limits are still the same.
func (j *Job) resumeTeam(ctx context.Context, tx pgx.Tx, schedule string) error {
	var keys map[string]string
	err := tx.QueryRow(ctx, `SELECT r.checkpoints FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id
 WHERE r.schedule_id=$1 AND r.turn_id<>$2 AND r.outcome='failed' AND r.limits_rev=$3 AND s.detail=r.detail AND s.cadence='once'
 AND r.started_at>now()-interval '7 days' AND r.checkpoints ? 'team' ORDER BY r.scheduled_for DESC LIMIT 1`, schedule, j.id, j.limitsRev).Scan(&keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := content.Document.Read(keys["team"])
	if err != nil {
		return nil // The files are only a shortcut.
	}
	var st teamState
	if json.Unmarshal(data, &st) != nil || len(st.Questions) > teamQuestions {
		return nil
	}
	restored := map[string]string{"team": keys["team"]}
	for i := range st.Questions {
		q := &st.Questions[i]
		q.Failed = false
		if q.Report == "" {
			continue
		}
		body, err := content.Document.Read(q.Report)
		if err != nil {
			q.Report = ""
			continue
		}
		q.body = string(body)
		restored["r"+strconv.Itoa(i)] = q.Report
	}
	j.saved = st
	// The new run owns the files too, in case it is interrupted as well.
	_, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET checkpoints=$2 WHERE turn_id=$1", j.id, restored)
	return err
}

// continueResearch schedules an interrupted run again. Public searches change
// nothing, so repeating the open ones is safe.
func continueResearch(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE chat_schedules s SET due_at=greatest(clock_timestamp(),r.scheduled_for+interval '1 millisecond'),rev=s.rev+1
 FROM chat_schedule_runs r JOIN topics rt ON true WHERE r.turn_id=$1 AND s.id=r.schedule_id AND rt.id=s.topic_id AND `+retryableResearch+`
 AND (SELECT count(*) FROM chat_schedule_runs old WHERE old.schedule_id=s.id AND old.outcome='failed' AND old.started_at>now()-interval '1 day')<=$2`, id, teamRestarts)
	return err
}

// keepLease renews the claim while research runs. The lease itself identifies
// this claim and stays as it is.
func (s *Store) keepLease(ctx context.Context, j *Job) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		save, stop := context.WithTimeout(ctx, 10*time.Second)
		if _, err := s.db.Exec(save, "UPDATE chat_entries SET renewed_at=now() WHERE message_id=$1 AND state='running' AND claimed_at=$2", j.id, j.lease); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("lease", err)
		}
		stop()
	}
}

func (c WorkChange) chooseTeam(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target != "" || c.Rev < 1 || c.Title != "" || c.At != "" || c.Answer != "" || c.Status != "on" && c.Status != "off" {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, "UPDATE attention_settings SET research_team=$2,rev=rev+1 WHERE rev=$1", c.Rev, c.Status == "on")
	if err == nil && tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	return err
}
