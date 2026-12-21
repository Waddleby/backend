package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/sandbox"
	"waddleby.local/waddleby/turn"
)

// Program state is owner-only. The model can author a new edition but
// cannot inspect results, arm timers or inherit a previous approval.
type AppRun struct {
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Duration int64     `json:"ms"`
}
type ProgramView struct {
	History  []AppRun          `json:"history,omitempty"`
	Language string            `json:"language,omitempty"`
	Download *sandbox.Download `json:"download,omitempty"`
	Log      []string          `json:"log,omitempty"`
	ID       string            `json:"id,omitempty"`
	Digest   string            `json:"digest,omitempty"`
	Access   []string          `json:"access"`
	Status   string            `json:"status"`
	Reason   string            `json:"reason,omitempty"`
	Cadence  string            `json:"cadence,omitempty"`
	Next     *time.Time        `json:"next,omitempty"`
	HTML     string            `json:"html,omitempty"`
}

const programRows = `(SELECT jsonb_agg(jsonb_build_object('id',d.id,'topicId',d.topic_id,'title',d.title,'rev',d.rev,
 'program',jsonb_strip_nulls(jsonb_build_object('access','[]'::jsonb,'status',p.status,'cadence',p.cadence,'next',date_trunc('second',p.due_at))))
 ORDER BY p.updated_at DESC) FROM program_runs p JOIN chat_documents d ON d.id=p.document_id AND d.rev=p.edition
 JOIN topics t ON t.id=d.topic_id WHERE t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND (p.due_at IS NOT NULL OR p.status='failed'))`

type programResult struct {
	Storage  map[string]string `json:"storage,omitempty"`
	Download *sandbox.Download `json:"download,omitempty"`
	sandbox.Result
	Sources []any `json:"sources"`
}

type programJob struct {
	scheduled, alert, transient                                     bool
	id, doc, topic, title, key, lease, grant, action, input, result string
	rev                                                             int64
	attempt                                                         int
}

// Compute a stable owner-visible grant from the exact document revision
// and current account policies. Never return principal IDs to the guest.
func (s *Store) programScope(ctx context.Context, doc string, rev int64, p sandbox.Program) (turn.Scope, []string, string) {
	scope := turn.Scope{Scheduled: true, Program: true, Routes: map[string]string{}}
	access := []string{}
	if p.Tasks {
		access = append(access, "Task titles and status in this conversation")
	}
	ids := []string{doc, strconv.FormatInt(rev, 10)}
	if p.Commitments {
		access = append(access, "Open commitments in this conversation · title, who is responsible, status and check date")
		ids = append(ids, "commitments-v1")
	}
	for _, id := range p.Files {
		var name, key string
		if !ValidID(id) || s.db.QueryRow(ctx, programFile, doc, id).Scan(&name, &key) != nil {
			return scope, append(access, "File unavailable"), ""
		}
		access = append(access, "File text · "+name)
		ids = append(ids, id, key)
	}
	if len(p.Reads) > 0 {
		var accounts []turn.ToolAccount
		if s.Gateway == nil {
			return turn.Scope{}, access, ""
		}
		raw, err := s.Gateway(ctx, turn.Scope{Scheduled: true}, turn.ToolQuery{Action: "list_mcp_tools"})
		if err != nil || json.Unmarshal([]byte(raw), &accounts) != nil {
			return turn.Scope{}, access, ""
		}
		blocked := false
		for _, r := range p.Reads {
			a := slices.IndexFunc(accounts, func(a turn.ToolAccount) bool {
				return a.ID == r.Account && a.Revision != "" && slices.Contains(a.Read, r.Tool)
			})
			args, _ := json.Marshal(r.Arguments, json.Deterministic(true))
			label := r.Account + " · " + r.Tool + " " + string(args)
			if a < 0 {
				access = append(access, "Unavailable · "+label)
				blocked = true
				continue
			}
			account := accounts[a]
			access = append(access, account.Name+" · "+label)
			scope.Routes[account.ID] = account.Revision
			ids = append(ids, account.ID, account.Revision, account.Principal)
		}
		if blocked {
			return scope, access, ""
		}
	}
	return scope, access, signature(ids...)
}

const programFile = `SELECT f.name,f.excerpt_key FROM chat_files f JOIN messages m ON m.id=f.id JOIN chat_documents d ON f.topic_id=d.topic_id
 WHERE d.id=$1 AND f.id=$2 AND m.erased_at IS NULL AND f.kind IN ('text','pdf','docx') AND f.excerpt_key IS NOT NULL`

func isProgram(text string) bool { _, err := sandbox.Parse(text); return err == nil }
func (s *Store) programView(ctx context.Context, d *Document) error {
	if d.Current != d.Rev || !strings.HasPrefix(strings.TrimSpace(d.Body), "```waddleby") {
		return nil
	}
	v := &ProgramView{Status: "idle", Access: []string{}}
	d.Program = v
	p, err := sandbox.Parse(d.Body)
	if err != nil {
		v.Status = "invalid"
		return nil
	}
	d.Interactive = true
	v.Language = p.Language
	if v.Language == "" {
		v.Language = "javascript"
	}
	var grant, key string
	err = s.db.QueryRow(ctx, `SELECT id::text,status,reason,cadence,date_trunc('second',due_at),grant_hash,coalesce(result_key,''),history FROM program_runs WHERE document_id=$1 AND edition=$2`, d.ID, d.Rev).Scan(&v.ID, &v.Status, &v.Reason, &v.Cadence, &v.Next, &grant, &key, &v.History)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var resolved turn.Scope
	resolved, v.Access, v.Digest = s.programScope(ctx, d.ID, d.Rev, p)
	if resolved.Routes == nil {
		v.Status = "blocked"
		v.Reason = "The connector service is unavailable."
		return nil
	}
	if v.Digest == "" || grant != "" && grant != v.Digest {
		v.Status = "blocked"
		v.Reason = "Permissions changed. Review access before running again."
		return nil
	}
	if key != "" {
		var output programResult
		raw, err := content.Program.Read(key)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &output); err != nil {
			return err
		}
		v.HTML = output.HTML
		v.Download = output.Download
		v.Log = output.Log
	}
	return nil
}

func (c WorkChange) queueProgram(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Cooldown != "" || c.Target == "" || c.Rev <= 0 || c.At != "" || c.Booking != nil || c.Restore != 0 || (c.RunID != "" && !ValidID(c.RunID)) {
		return ErrWorkInvalid
	}
	var key, title, id, grant, result, state, cadence string
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT d.content_key,d.title,coalesce(p.id::text,''),coalesce(p.grant_hash,''),coalesce(p.result_key,''),coalesce(p.status,''),coalesce(p.cadence,''),NOT a.paused AND a.initiative<>'Quiet'
 FROM chat_documents d JOIN topics t ON t.id=d.topic_id CROSS JOIN chat_automation a LEFT JOIN program_runs p ON p.document_id=d.id
 WHERE d.id=$1 AND d.rev=$2 AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)`, c.Target, c.Rev).Scan(&key, &title, &id, &grant, &result, &state, &cadence, &allowed)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && id != c.RunID {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Status == "stop" || c.Status == "clear" {
		if id == "" || c.Digest != "" || c.Title != "" || c.Answer != "" {
			return ErrWorkInvalid
		}
		if c.Status == "clear" {
			_, err = tx.Exec(ctx, "DELETE FROM program_runs WHERE document_id=$1", c.Target)
		} else {
			_, err = tx.Exec(ctx, `UPDATE program_runs SET id=$2,status='cancelled',reason='',due_at=NULL,lease=NULL,cadence='once',updated_at=now() WHERE document_id=$1`, c.Target, c.CommandID)
		}
		return err
	}
	if !allowed || state == "queued" || state == "running" {
		return ErrWorkBusy
	}
	if !slices.Contains([]string{"once", "quarter_hour", "hourly", "daily", "interact"}, c.Status) || len(c.Digest) != 64 {
		return ErrWorkInvalid
	}
	if err = loadMarkdown(content.Document, title, &key); err != nil {
		return err
	}
	if _, err = sandbox.Parse(key); err != nil {
		return ErrWorkInvalid
	}
	input := map[string]string{}
	action := ""
	if c.Status == "interact" {
		if grant != c.Digest || result == "" || !sandbox.ValidAction(c.Title) || json.Unmarshal([]byte(c.Answer), &input) != nil || input == nil || len(input) > 32 {
			return ErrWorkInvalid
		}
		for name := range input {
			if !sandbox.ValidAction(name) {
				return ErrWorkInvalid
			}
		}
		action = c.Title
		c.Status = cadence
	} else if c.Answer != "" || c.Title != "" {
		return ErrWorkInvalid
	}
	if grant != c.Digest {
		result = ""
	}
	if id == "" || cadence == "once" && c.Status != "once" {
		var full bool
		if err = tx.QueryRow(ctx, `SELECT count(*)>=24 FROM program_runs WHERE due_at IS NOT NULL OR status='running'`).Scan(&full); err != nil {
			return err
		}
		if full {
			return ErrWorkBusy
		}
	}
	b, err := json.Marshal(input)
	if err != nil {
		return err
	}
	saved, err := content.Program.Put(ctx, tx, b)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO program_runs(document_id,edition,id,grant_hash,cadence,action,input_key,result_key,status,due_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,nullif($8,''),'queued',now())
 ON CONFLICT(document_id) DO UPDATE SET edition=excluded.edition,id=excluded.id,failures=0,alert_sent=program_runs.alert_sent AND program_runs.grant_hash=excluded.grant_hash,grant_hash=excluded.grant_hash,cadence=excluded.cadence,action=excluded.action,input_key=excluded.input_key,result_key=excluded.result_key,status='queued',reason='',lease=NULL,attempts=0,due_at=now(),updated_at=now()`, c.Target, c.Rev, c.CommandID, c.Digest, c.Status, action, saved, result)
	return err
}

// A dedicated serial lane keeps model slots available for conversation.
// Missed intervals coalesce. After a crash only bounded reads and pure
// computation replay, and only the current lease may publish.
func (s *Store) RunPrograms(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.runProgram(ctx); err != nil && ctx.Err() == nil {
				s.Metrics.LogWarning("program", err)
			}
		}
	}
}

const dueProgram = ` FROM program_runs p JOIN chat_documents d ON d.id=p.document_id AND d.rev=p.edition
 JOIN topics t ON t.id=d.topic_id CROSS JOIN chat_automation a
 WHERE t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND NOT a.paused AND a.initiative<>'Quiet' AND p.due_at<=now() AND
 (p.status IN ('queued','ready') OR p.status='running' AND p.started_at<now()-interval '90 seconds')`

func (s *Store) claimProgram(ctx context.Context) (*programJob, error) {
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT"+dueProgram+")").Scan(&due); err != nil || !due {
		return nil, err
	}
	var j programJob
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		err := tx.QueryRow(ctx, `SELECT p.id::text,d.id::text,d.topic_id::text,d.title,d.content_key,d.rev,p.grant_hash,p.action,p.input_key,coalesce(p.result_key,''),p.attempts+1,p.status='ready'`+dueProgram+` ORDER BY p.due_at,p.id LIMIT 1 FOR UPDATE OF p`).Scan(&j.id, &j.doc, &j.topic, &j.title, &j.key, &j.rev, &j.grant, &j.action, &j.input, &j.result, &j.attempt, &j.scheduled)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		j.lease = newID()
		_, err = tx.Exec(ctx, `UPDATE program_runs SET status='running',lease=$2,started_at=now(),attempts=attempts+1,updated_at=now() WHERE id=$1`, j.id, j.lease)
		return true, err
	})
	if err != nil || j.lease == "" {
		return nil, err
	}
	return &j, nil
}

func (s *Store) runProgram(ctx context.Context) error {
	j, err := s.claimProgram(ctx)
	if err != nil && ctx.Err() == nil {
		s.Metrics.Count("program_claim", "error")
	}
	if err != nil || j == nil {
		return err
	}
	run, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				if !s.programActive(run, j) {
					cancel()
					return
				}
			}
		}
	}()
	work := s.Metrics.Begin("program")
	output, reason := s.executeProgram(run, j)
	cancel()
	<-done
	if ctx.Err() != nil {
		work.End("canceled")
		return ctx.Err()
	}
	published, err := s.publishProgram(ctx, j, output, reason)
	switch {
	case errors.Is(err, context.Canceled):
		work.End("canceled")
	case err != nil:
		work.End("failed")
	case !published:
		work.End("superseded")
	case reason != "":
		work.End("failed")
	default:
		work.End("ok")
	}
	return err
}

func (s *Store) programActive(ctx context.Context, j *programJob) bool {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM program_runs p JOIN chat_documents d ON d.id=p.document_id AND d.rev=p.edition JOIN topics t ON t.id=d.topic_id CROSS JOIN chat_automation a WHERE p.id=$1 AND p.lease=$2 AND NOT a.paused AND a.initiative<>'Quiet' AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible))`, j.id, j.lease).Scan(&ok)
	return err == nil && ok
}

func (s *Store) executeProgram(ctx context.Context, j *programJob) ([]byte, string) {
	if j.attempt > 2 {
		return nil, "Interrupted twice. Run again to retry."
	}
	script := j.key
	if err := loadMarkdown(content.Document, j.title, &script); err != nil {
		return nil, "Document unavailable."
	}
	p, err := sandbox.Parse(script)
	if err != nil {
		return nil, "Check the program format."
	}
	scope, _, grant := s.programScope(ctx, j.doc, j.rev, p)
	if scope.Routes == nil {
		j.transient = true
		return nil, "The connector service is unavailable."
	}
	if grant == "" || grant != j.grant {
		return nil, "Access changed. Review this version."
	}
	scope.Topic = j.topic
	env := sandbox.Environment{Now: time.Now().UTC().Format(time.RFC3339), Action: j.action, Tasks: []map[string]string{}, Sources: []any{}}
	env.Files = []map[string]string{}
	for _, id := range p.Files {
		var name, key string
		if err := s.db.QueryRow(ctx, programFile, j.doc, id).Scan(&name, &key); err != nil {
			return nil, "File unavailable."
		}
		b, e := content.Excerpt.Read(key)
		if e != nil {
			return nil, "File unavailable."
		}
		env.Files = append(env.Files, map[string]string{"name": name, "text": string(b)})
	}
	raw, err := content.Program.Read(j.input)
	if err != nil || json.Unmarshal(raw, &env.Input) != nil {
		return nil, "Input unavailable."
	}
	if j.result != "" {
		var previous programResult
		raw, err := content.Program.Read(j.result)
		if err != nil || json.Unmarshal(raw, &previous) != nil {
			return nil, "Previous result unavailable."
		}

		env.State = previous.State
		env.Storage = previous.Storage
		if j.action != "" {
			env.Sources = previous.Sources
		}
	}
	if j.action == "" {
		env.Input = map[string]string{}
	}
	if env.State == nil {
		env.State = map[string]any{}
	}
	env.Commitments = []map[string]string{}
	if p.Commitments {
		if err = s.db.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('title',title,'waitingOn',waiting_on,'state',state,'checkAt',date_trunc('second',due_at)) ORDER BY due_at,id),'[]')
 FROM (SELECT id,title,waiting_on,state,due_at FROM chat_commitments WHERE topic_id=$1 AND state IN ('waiting','due') ORDER BY due_at,id LIMIT 60) active`, j.topic).Scan(&env.Commitments); err != nil {
			return nil, "Commitments unavailable."
		}
	}
	if p.Tasks {
		if err = s.db.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('title',title,'state',state) ORDER BY updated_at DESC),'[]') FROM (SELECT title,state,updated_at FROM chat_tasks WHERE topic_id=$1 AND codex_visible AND state<>'cancelled' ORDER BY updated_at DESC LIMIT 60) recent`, j.topic).Scan(&env.Tasks); err != nil {
			return nil, "Task list unavailable."
		}
	}
	if j.action == "" {
		for _, r := range p.Reads {
			if !s.programActive(ctx, j) {
				return nil, "Stopped."
			}
			args, _ := json.Marshal(r.Arguments, json.Deterministic(true))
			response, err := s.Gateway(ctx, scope, turn.ToolQuery{Action: "call_mcp_tool", Account: r.Account, Tool: r.Tool, Arguments: string(args)})
			if err != nil || len(response) > 48<<10 {
				j.transient = err != nil
				return nil, "Read failed or exceeded 48 KB. Check permissions and narrow the request."
			}
			var value any
			if json.Unmarshal([]byte(response), &value) != nil {
				value = response
			}
			env.Sources = append(env.Sources, value)
		}
	}
	if !s.programActive(ctx, j) {
		return nil, "Stopped."
	}
	if env.Storage == nil {
		env.Storage = map[string]string{}
	}
	result, err := p.Run(ctx, env)
	if errors.Is(err, sandbox.ErrMarkup) {
		return nil, "Unsupported HTML. Use local styles, text, fields and action buttons."
	}
	if err != nil {
		return nil, "Check the program, output format and execution limits."
	}
	if len(p.Reads) > 0 || len(p.Files) > 0 {
		verified, _, current := s.programScope(ctx, j.doc, j.rev, p)
		if verified.Routes == nil {
			j.transient = true
			return nil, "The connector service is unavailable."
		}
		if current != grant {
			return nil, "Access changed. Review this version."
		}
	}
	file, err := result.Export.Render()
	if err != nil {
		return nil, "Invalid export or file too large."
	}
	result.Export = nil
	j.alert = result.Alert
	b, err := json.Marshal(programResult{Download: file, Storage: env.Storage, Result: result, Sources: env.Sources})
	if err != nil || len(b) > 256<<10 {
		return nil, "Result too large."
	}
	return b, ""
}

func (s *Store) publishProgram(ctx context.Context, j *programJob, output []byte, reason string) (bool, error) {
	published := false
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var key string
		if reason == "" {
			var err error
			key, err = content.Program.Put(ctx, tx, output)
			if err != nil {
				return false, err
			}
		}
		var stopped, delivered bool
		err := tx.QueryRow(ctx, `UPDATE program_runs p SET id=gen_random_uuid(),status=CASE WHEN $3='' OR cadence<>'once' AND ($5 OR $6 AND failures<2) THEN 'ready' ELSE 'failed' END,
 failures=CASE WHEN $3='' THEN 0 WHEN $5 THEN failures ELSE failures+1 END,
 alert_sent=CASE WHEN $3='' AND NOT $7 THEN false ELSE alert_sent END,
 reason=$3,result_key=coalesce(nullif($4,''),result_key),updated_at=now(),lease=NULL,attempts=0,action='',
 history=jsonb_build_array(jsonb_build_object('at',date_trunc('second',now()),'status',CASE WHEN $3='' THEN 'ready' ELSE 'failed' END,'ms',greatest(0,(extract(epoch FROM clock_timestamp()-p.started_at)*1000)::bigint))) || (p.history - 11),
 due_at=CASE WHEN $3='' OR $5 OR $6 AND failures<2 THEN CASE cadence WHEN 'quarter_hour' THEN now()+interval '15 minutes' WHEN 'hourly' THEN now()+interval '1 hour' WHEN 'daily' THEN now()+interval '1 day' END END
 FROM chat_documents d JOIN topics t ON t.id=d.topic_id CROSS JOIN chat_automation a
 WHERE p.id=$1 AND p.lease=$2 AND p.document_id=d.id AND p.edition=d.rev AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible) AND NOT a.paused AND a.initiative<>'Quiet' RETURNING p.status='failed' AND p.cadence<>'once',p.alert_sent`, j.id, j.lease, reason, key, j.action != "", j.transient, j.alert).Scan(&stopped, &delivered)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		published = true
		if stopped {
			_, err = appendMessage(ctx, tx, j.topic, newID(), "Scheduled refreshes stopped for “"+j.title+"”. Check the app in Artifacts before running it again.", nil, nil)
			return true, err
		}
		if j.scheduled && j.alert && !delivered && reason == "" {
			now := s.schedule.now().In(s.schedule.zone)
			var enabled bool
			if err := tx.QueryRow(ctx, `SELECT app_alerts AND attention_allowed(topic_area(topic_id),$2::text::timestamp,false) FROM chat_documents WHERE id=$1`, j.doc, wall(now)).Scan(&enabled); err != nil {
				return false, err
			}
			if enabled && !s.schedule.quiet(now) {
				id := newID()
				if _, err := appendMessage(ctx, tx, j.topic, id, "An alert is ready in “"+j.title+"”. Open it in Artifacts → Apps.", nil, nil); err != nil {
					return false, err
				}
				if _, err := tx.Exec(ctx, "UPDATE program_runs SET alert_sent=true WHERE document_id=$1", j.doc); err != nil {
					return false, err
				}
				return true, queueAlert(ctx, tx, id, "update")
			}
		}
		return true, nil
	})
	return published && err == nil, err
}
