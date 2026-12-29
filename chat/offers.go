package chat

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"slices"

	"waddleby.local/waddleby/turn"
)

// Most requests need one of a few tools. A turn gets those with their
// definitions and finds any other by listing them. The gateway takes the first
// ones that the owner has connected.
var (
	// One order serves chats, topics and calls. Orders of their own covered no
	// more of their recorded requests.
	likelyTools = []string{
		"gmail.search_threads", "gmail.get_thread", "calendar.list_events", "homeassistant.control_device", "contacts.search_contacts",
		"calendar.get_event", "gmail.send_message", "gmail.reply", "weather.get_forecast", "calendar.search_events",
		"calendar.create_event", "calendar.respond_to_event", "calendar.update_event", "drive.search_files", "drive.read_file_content",
		// The usual first question to every other service.
		"maps.calculate_route", "sbb.check_journeys", "tasks.list_tasks", "github.search_issues", "github.issue_read",
		"linear.ListIssues", "notion.notion-search", "notion.notion-fetch", "slack.slack_list_user_channels", "slack.slack_read_channel",
		"discord.find_channels", "docs.read_document", "sheets.read_range", "t3code.list_threads", "feeds.list_articles",
		"homeassistant.read_device_history", "maps.resolve_place",
	}
	// What a topic of this area adds, before it has used any tool.
	areaTools = map[string][]string{
		"open_source": {"github.pull_request_read", "github.list_pull_requests"},
		"work":        {"linear.SearchEntities", "linear.GetCurrentUser"},
	}
)

// offers describes the tools that this turn will probably need. Without them
// the turn lists its tools as before, so a failure costs only time.
func (s *Store) offers(ctx context.Context, j *Job, scope turn.Scope) *turn.Offers {
	out, err := s.findOffers(ctx, j, scope)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("tool offers unavailable")
		}
		return nil
	}
	return out
}

func (s *Store) findOffers(ctx context.Context, j *Job, scope turn.Scope) (*turn.Offers, error) {
	query := turn.OfferQuery{Likely: likelyTools}
	var area string
	var accounts, tools []string
	// Only names leave the record of earlier turns, and the gateway checks the
	// permission of each one again. What the owner erased or cleared is over.
	if err := s.db.QueryRow(ctx, `WITH used AS (
 SELECT step->'input'->>'account' AS account,step->'input'->>'tool' AS tool,max(a.started_at) AS at
 FROM inference_attempts a JOIN messages m ON m.id=a.job_id JOIN chat_entries e ON e.message_id=m.id CROSS JOIN LATERAL jsonb_array_elements(a.steps) step
 WHERE m.topic_id=$1 AND a.kind='chat' AND a.started_at>now()-interval '14 days' AND m.erased_at IS NULL
 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat OR b.chat_id=$1),0)
 AND step->>'name'='call_mcp_tool' AND NOT coalesce((step->>'failed')::boolean,false)
 AND step->'input'->>'account' IS NOT NULL AND step->'input'->>'tool' IS NOT NULL GROUP BY 1,2 ORDER BY at DESC,1,2 LIMIT 24)
 SELECT coalesce(topic_area($1),''),ARRAY(SELECT account FROM used ORDER BY at DESC,account,tool),ARRAY(SELECT tool FROM used ORDER BY at DESC,account,tool)`, j.topic).Scan(&area, &accounts, &tools); err != nil {
		return nil, err
	}
	for i, account := range accounts {
		query.Used = append(query.Used, turn.ToolKey(account, tools[i]))
	}
	if !j.main {
		query.Used = append(query.Used, areaTools[area]...)
	}
	arguments, err := json.Marshal(query)
	if err != nil {
		return nil, err
	}
	raw, err := s.Gateway(ctx, scope, turn.ToolQuery{Action: turn.OfferTools, Arguments: string(arguments)})
	if err != nil {
		return nil, err
	}
	var out turn.Offers
	if err := json.Unmarshal([]byte(raw.Text), &out); err != nil {
		return nil, err
	}
	for _, o := range slices.Concat(out.Core, out.Recent) {
		for i, a := range o.Accounts {
			if a.Principal != "" {
				if err := s.db.QueryRow(ctx, "SELECT mcp_area($1,$2)", a.ID, "mcp:"+a.Principal).Scan(&o.Accounts[i].Area); err != nil {
					return nil, err
				}
			}
			o.Accounts[i].Principal = ""
		}
	}
	return &out, nil
}
