package chat

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// So many findings are enough for a table that someone reads.
const browserSaved = 40

// browserFinding is one thing that a job saw on a page. It is a claim of the
// model. The address is from the browser service.
type browserFinding struct{ Body, Link string }

// saveFindings keeps what the model found on a page of the job.
func (s *Store) saveFindings(ctx context.Context, r *browserRun, tab string, bodies []string) turn.BrowserView {
	page, open := r.link, len(r.tabs) > 1
	switch {
	case r.tabs == nil:
		return turn.BrowserView{Problem: "Nothing was saved. Read the page first, so that its address is right."}
	case open && tab == "":
		return turn.BrowserView{Problem: "Nothing was saved. Several tabs are open, so name the one that shows it."}
	case open && r.tabs[tab] == "":
		return turn.BrowserView{Problem: "There is no tab with this name. Nothing was saved."}
	case open:
		page = r.tabs[tab]
	case tab != "" && r.several:
		return turn.BrowserView{Problem: "Nothing was saved. Only one tab is left. Leave out its name if its page shows this."}
	}
	link, added := agenttools.BrowserLink(page), []browserFinding{}
	for _, body := range bodies {
		f := browserFinding{clipBytes(strings.TrimSpace(agenttools.OneLine(body)), 2048), link}
		if f.Body == "" || len(r.findings)+len(added) >= browserSaved || slices.Contains(r.findings, f) || slices.Contains(added, f) {
			continue
		}
		added = append(added, f)
	}
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		for _, f := range added {
			// A job that was stopped meanwhile keeps what it had.
			if _, err := tx.Exec(ctx, "INSERT INTO browser_findings(run_id,body,link) SELECT id,$3,$4 FROM browser_runs WHERE id=$1 AND state='running' AND claimed_at=$2", r.id, r.lease, f.Body, f.Link); err != nil {
				return false, err
			}
		}
		return false, nil
	})
	if ctx.Err() != nil {
		return turn.BrowserView{Stop: true}
	}
	if err != nil {
		s.Metrics.Warn("browser", err)
		return turn.BrowserView{Problem: "Not saved. Go on, and put it into the report."}
	}
	r.findings = append(r.findings, added...)
	note := fmt.Sprintf("%d saved in all.", len(r.findings))
	if len(r.findings) >= browserSaved {
		note += " That is the most this task can keep, so finish with report."
	}
	return turn.BrowserView{Note: note}
}

// browserFindings are those since the last result, for the next turn of the job.
func browserFindings(ctx context.Context, tx pgx.Tx, id string) ([]browserFinding, error) {
	rows, err := tx.Query(ctx, `SELECT body,link FROM browser_findings WHERE run_id=$1
 AND at>coalesce((SELECT max(at) FROM browser_messages WHERE run_id=$1 AND message_id IS NOT NULL),'-infinity') ORDER BY n LIMIT $2`, id, browserSaved)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[browserFinding])
}

// savedForOwner lists what a job saved, for a message without a result. A new
// wish, a sent form or a sign-in makes everything before it outdated. After an
// answer, a no or the owner's own hands on the page it may still help, so it
// stands apart from what came later.
func savedForOwner(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	rows, err := tx.Query(ctx, `WITH said AS (SELECT at,CASE WHEN message_id IS NOT NULL THEN 'result' WHEN author='you' THEN coalesce(decision->>'kind','wish') END AS kind FROM browser_messages WHERE run_id=$1),
 apart AS (SELECT coalesce((SELECT max(at) FROM said WHERE kind IN ('answer','decline','site')),'-infinity') AS answer,
  CASE WHEN EXISTS(SELECT FROM browser_runs WHERE id=$1 AND waits_for='window') THEN 'infinity' ELSE coalesce((SELECT max(at) FROM browser_notes WHERE run_id=$1 AND body=$3),'-infinity') END AS hands)
 SELECT body,link,at<=greatest(answer,hands),hands>answer FROM browser_findings,apart
 WHERE run_id=$1 AND at>coalesce((SELECT max(at) FROM said WHERE kind IN ('result','wish','approve','signIn')),'-infinity') ORDER BY n LIMIT $2`, id, browserSaved, windowBack)
	if err != nil {
		return "", err
	}
	type entry struct {
		browserFinding
		Earlier, Hands bool
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (e entry, err error) {
		return e, row.Scan(&e.Body, &e.Link, &e.Earlier, &e.Hands)
	})
	if err != nil {
		return "", err
	}
	var now, earlier []browserFinding
	for _, e := range found {
		if e.Earlier {
			earlier = append(earlier, e.browserFinding)
		} else {
			now = append(now, e.browserFinding)
		}
	}
	text := ""
	if len(now) > 0 {
		text = "Found so far:\n\n" + findingLines(now, 5000)
	}
	if len(earlier) > 0 {
		before := "Before your last answer"
		if found[0].Hands {
			before = "Before you used the page"
		}
		text += "\n" + before + ":\n\n" + findingLines(earlier, 7000-len(text))
	}
	return strings.TrimSpace(text), nil
}

// findingLines lists whole findings up to a limit and says how many are missing.
func findingLines(findings []browserFinding, limit int) string {
	var b strings.Builder
	for i, f := range findings {
		line := "- " + f.Body
		if f.Link != "" {
			line += fmt.Sprintf(" ([%s](%s))", siteOf(f.Link), strings.NewReplacer("(", "%28", ")", "%29").Replace(f.Link))
		}
		if b.Len()+len(line) > limit {
			fmt.Fprintf(&b, "\n%d more didn’t fit here.\n", len(findings)-i)
			break
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}
