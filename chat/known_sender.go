package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// needsSender reports whether a mail would ring now if the owner knows who sent
// it. By day nobody has to be asked.
func (s *Store) needsSender(item wakeItem, d decision) bool {
	return d.Decision == "urgent" && d.Urgency == "irreversible_loss" && agenttools.Provider(item.connector) == "google" &&
		strings.HasPrefix(item.Resource, "mail:") && s.schedule.quiet(s.schedule.now())
}

// askSender lets the gateway look up the sender of one mail that was checked
// alone. The answer is used once and never stored. Without one the sender stays
// unknown.
func (s *Store) askSender(ctx context.Context, j *Job, decisions map[string]decision) {
	if len(j.events) != 1 || s.Gateway == nil || !s.needsSender(j.events[0], decisions[j.events[0].ID]) {
		return
	}
	item := &j.events[0]
	// A restart must not turn a loss into news for the morning.
	ctx, stop := saveContext(ctx, 10*time.Second)
	defer stop()
	var route, revision string
	err := s.db.QueryRow(ctx, "SELECT route,revision FROM mcp_polls WHERE connector=$1 AND principal=$2 AND route=$1||'.gmail'", item.connector, item.account).Scan(&route, &revision)
	if err == nil {
		data, e := s.Gateway(ctx, turn.Scope{Scheduled: true, PollRevision: revision}, turn.ToolQuery{Action: turn.GmailSenderCheck, Account: route, Tool: turn.PollTool("gmail"), Arguments: strings.TrimPrefix(item.Resource, "mail:")})
		var out turn.GmailSender
		if err = e; err == nil {
			err = json.Unmarshal([]byte(data.Text), &out, json.RejectUnknownMembers(true))
		}
		if err == nil {
			item.known = &out.Known
		}
	}
	if err != nil {
		s.Metrics.LogWarning("poll", err)
	}
}

// checkSenderAgain puts a mail back that cannot ring yet. After a check with
// others it is checked alone, because their senders could ask for an alarm in
// its name. If Gmail gave no answer it gets one more try. An update that failed
// before is always checked alone.
func checkSenderAgain(ctx context.Context, tx pgx.Tx, item wakeItem, alone bool) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE connector_events SET state='queued',busy_delay=0,started_at=NULL,failures=failures+1,
 retry_at=CASE WHEN $2 THEN now()+interval '30 seconds' END WHERE id=$1 AND state='running' AND failures<2`, item.ID, alone)
	return tag.RowsAffected() > 0, err
}
