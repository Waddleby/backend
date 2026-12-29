package chat

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Progress is best effort. Only the still-running occurrence can change.
// Merge in first-observed order under the same lock as other workspace updates.
func (s *Store) recordResearch(ctx context.Context, id string, hosts, lookups []string) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_ = s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		return mergeResearch(ctx, tx, id, hosts, lookups)
	})
}

func mergeResearch(ctx context.Context, tx pgx.Tx, id string, hosts, lookups []string) (bool, error) {
	sites, queries := []string{}, []string{}
	for _, q := range lookups {
		turn.AddQuery(&queries, q)
	}
	for _, host := range hosts {
		turn.AddSite(&sites, host)
	}
	if len(sites)+len(queries) == 0 {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_schedule_runs r SET visited_sites=ARRAY(
            SELECT site FROM unnest(r.visited_sites || $2::text[]) WITH ORDINALITY v(site,pos)
            GROUP BY site ORDER BY min(pos) LIMIT 32),
            search_queries=ARRAY(SELECT q FROM unnest(r.search_queries || $3::text[]) WITH ORDINALITY v(q,pos)
              GROUP BY q ORDER BY min(pos) LIMIT 24)
            WHERE turn_id=$1 AND outcome='running'
            AND ((cardinality(visited_sites)<32 AND NOT visited_sites @> $2::text[]) OR
                 (cardinality(search_queries)<24 AND NOT search_queries @> $3::text[]))
            AND EXISTS(SELECT FROM chat_schedules s WHERE s.id=r.schedule_id AND s.kind='research')`, id, sites, queries)
	return tag.RowsAffected() > 0, err
}

// Slots is how much of the ordinary capacity a job takes. Research has its own
// places. See SetResearchLanes.
func (j *Job) Slots() int {
	if j.long() {
		return 0
	}
	return 1
}

func addUsage(dst *turn.Metrics, m turn.Metrics) {
	if m.Model != "" {
		dst.Model = m.Model
	}
	dst.ModelRounds += m.ModelRounds
	dst.Tokens += m.Tokens
	dst.Input += m.Input
	dst.Output += m.Output
	dst.Cached += m.Cached
	dst.Searches += m.Searches
	dst.Reads += m.Reads
}

func researchCall(ctx context.Context, run turn.Runner, r turn.Request) (turn.Answer, error) {
	lost := false
	for n := 0; ; n++ {
		if ctx.Err() != nil {
			return turn.Answer{}, ctx.Err()
		}
		a, err := run(ctx, r, nil, nil)
		// A refusal costs nothing, so wait for room. After a lost connection
		// one more public search is safe. Any other failure is final.
		if !refused(err) {
			if err == nil || lost || errors.Is(err, turn.ErrFailed) || ctx.Err() != nil {
				return a, err
			}
			lost = true
		}
		select {
		case <-ctx.Done():
			return turn.Answer{}, ctx.Err()
		case <-time.After(time.Second << min(n, 6)):
		}
	}
}

// linkTarget finds the address of a Markdown link. The provider cites inside
// the text this way, also for pages that a researcher does not list again.
var linkTarget = regexp.MustCompile(`\]\((https://[^\s<>"\x60\[\]]+)`)

// sourcedReport returns a report whose source lines are plain addresses. It is
// empty unless a researcher gave every one of them, either on a line of its own
// or as the target of a link. Unknown lists the others.
func sourcedReport(report, notes string) (text string, unknown []string) {
	if len(report) > 16000 {
		return "", nil
	}
	known := map[string]bool{}
	for l := range strings.Lines(notes) {
		known[agenttools.Untracked(listed(l))] = true
	}
	for _, m := range linkTarget.FindAllStringSubmatch(notes, -1) {
		known[agenttools.Untracked(agenttools.Address(m[1]))] = true
	}
	found, plain := false, true
	lines := strings.Split(report, "\n")
	for i, l := range lines {
		if !strings.Contains(l, "://") {
			continue
		}
		l = agenttools.Untracked(listed(l))
		if known[l] && strings.HasPrefix(l, "https://") {
			lines[i], found = l, true
			continue
		}
		plain = false
		for _, link := range httpsLink.FindAllString(l, -1) {
			if link = agenttools.Address(link); !known[link] {
				unknown = append(unknown, link)
			}
		}
	}
	if !found || !plain {
		return "", unknown
	}
	return strings.Join(lines, "\n"), nil
}

// listed is a line without the mark of a list.
func listed(line string) string {
	line = strings.TrimSpace(line)
	for _, mark := range []string{"- ", "* ", "• "} {
		line = strings.TrimSpace(strings.TrimPrefix(line, mark))
	}
	return line
}
