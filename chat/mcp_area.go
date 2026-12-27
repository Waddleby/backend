package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Resolve preferences in the worker. A contact's message cannot set them. A
// grant identifier never goes to inference or a client.
func (s *Store) accountCatalog(ctx context.Context, j *Job, raw string) (string, error) {
	var accounts []struct {
		turn.ToolAccount
		Recent     []string `json:"recentActivity,omitempty"`
		Transcript string   `json:"meetTranscript,omitempty"`
	}
	if json.Unmarshal([]byte(raw), &accounts) != nil {
		return "", ErrWorkInvalid
	}
	j.accounts = map[string]turn.ToolAccount{}
	for i, a := range accounts {
		if j.interactive && !j.scheduled && j.resume == "" {
			j.accounts[a.ID] = a.ToolAccount
			accounts[i].Revision = ""
		}
		if j.check != nil && j.check.Meet != nil {
			m := j.check.Meet
			if m.Account != a.ID || a.Service != "meet" || j.check.Calendar == "" || j.check.Routes[a.ID] == "" || !slices.Contains(a.Read, "read_meet_transcript") || s.Gateway == nil {
				return "", ErrWorkInvalid
			}
			accounts[i].Read, accounts[i].Principal = nil, ""
			get, _ := j.check.inbox.LoadOrStore(a.ID, sync.OnceValue(func() string {
				args, _ := json.Marshal(map[string]string{"meetingCode": m.Code, "at": m.At.UTC().Format(time.RFC3339)})
				raw, err := s.Gateway(ctx, turn.Scope{Scheduled: true, Topic: j.topic, Calendar: j.check.Calendar, Routes: j.check.Routes}, turn.ToolQuery{Account: m.Account, Action: "call_mcp_tool", Tool: "read_meet_transcript", Arguments: string(args)})
				var snapshot struct {
					State string `json:"state"`
					Text  string `json:"text"`
				}
				if err != nil || json.Unmarshal([]byte(raw.Text), &snapshot) != nil {
					return ""
				}
				if snapshot.State == "active" || snapshot.State == "processing" {
					j.check.waitingForTranscript.Store(true)
				}
				if snapshot.State != "ready" || strings.TrimSpace(snapshot.Text) == "" {
					return ""
				}
				j.check.notes.Store(snapshot.Text, true)
				j.check.read.Store(true)
				return snapshot.Text
			}))
			accounts[i].Transcript = get.(func() string)()
			continue
		}
		if j.check != nil && j.check.Slot == "welcome" && a.Service == "gmail" {
			accounts[i].Read = nil
			accounts[i].Recent = nil
			if a.Poll && a.Principal != "" && j.check.Routes[a.ID] != "" && slices.Contains(a.Read, "search_threads") && s.Gateway != nil {
				get, _ := j.check.inbox.LoadOrStore(a.ID, sync.OnceValue(func() []string {
					data, err := s.Gateway(ctx, turn.Scope{Scheduled: true, Topic: j.topic, Routes: j.check.Routes}, turn.ToolQuery{Account: a.ID, Tool: "search_threads", Action: turn.WelcomeInbox})
					var page struct {
						Messages []struct {
							From    string `json:"from"`
							Subject string `json:"subject"`
						} `json:"messages"`
					}
					if err != nil || json.Unmarshal([]byte(data.Text), &page) != nil || len(page.Messages) > 10 {
						return nil
					}
					result := []string{}
					for _, row := range page.Messages {
						result = append(result, row.From+" — "+row.Subject)
					}
					j.check.read.Store(true)
					return result
				}))
				accounts[i].Recent = get.(func() []string)()
			}
			accounts[i].Principal = ""
			continue
		}
		if a.Principal != "" {
			if err := s.db.QueryRow(ctx, "SELECT mcp_area($1,$2)", a.ID, "mcp:"+a.Principal).Scan(&accounts[i].Area); err != nil {
				return "", err
			}
			j.accounts[a.ID] = a.ToolAccount
			accounts[i].Recent = nil
			if j.check != nil && j.check.Slot == "welcome" && a.Poll && j.check.Routes[a.ID] != "" && slices.Contains(a.Read, turn.PollTool(a.Service)) {
				// One grant may back both Gmail and Calendar. Never use a sibling
				// service, an older policy, or a failed/partial scan as evidence.
				prefix := map[string]string{"calendar": "calendar:", "drive": "drive:"}[a.Service]
				if prefix != "" {
					err := s.db.QueryRow(ctx, `SELECT ARRAY(SELECT r->>'state' FROM mcp_polls p
         JOIN connector_accounts c ON c.id=p.connector AND c.account=p.principal
         CROSS JOIN LATERAL jsonb_array_elements(c.resources) r
         WHERE p.route=$1 AND p.principal=$2 AND p.revision=$3 AND p.failures=0 AND p.reason<>'catch_up'
         AND p.last_success>=$4 AND starts_with(r->>'id',$5) AND coalesce(r->>'excluded','false')='false' LIMIT 5)`, a.ID, "mcp:"+a.Principal, j.check.Routes[a.ID], s.schedule.now().Add(-35*time.Minute), prefix).Scan(&accounts[i].Recent)
					if err != nil {
						return "", err
					}
					if len(accounts[i].Recent) > 0 {
						j.check.read.Store(true)
					}
				}
			}
		}
		accounts[i].Principal = ""
	}
	data, err := json.Marshal(accounts)
	return string(data), err
}

func (j *Job) changeAccountArea(ctx context.Context, tx pgx.Tx, p agenttools.Proposal) error {
	a, ok := j.accounts[p.Attention.Account]
	area := p.Attention.Area
	quote := strings.ToLower(p.Detail)
	if !j.main || p.Attention.Repositories != nil || !ok || a.Principal == "" || !p.Attention.Valid() || !strings.Contains(quote, strings.ToLower(a.Name)) || !strings.Contains(quote, area) {
		return ErrWorkInvalid
	}
	return assignArea(ctx, tx, j.attentionRev, a.ID, "mcp:"+a.Principal, *p.Attention)
}

func assignArea(ctx context.Context, tx pgx.Tx, rev int64, route, principal string, c agenttools.AttentionEdit) error {
	tag, err := tx.Exec(ctx, "UPDATE attention_settings SET rev=rev+1 WHERE rev=$1", rev)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if c.Mode == "auto_account" {
		_, err = tx.Exec(ctx, "DELETE FROM mcp_area_choices WHERE route=$1 AND principal=$2", route, principal)
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO mcp_area_choices(route,principal,area) VALUES($1,$2,$3)
 ON CONFLICT(route,principal) DO UPDATE SET area=excluded.area`, route, principal, c.Area)
	}
	if err != nil {
		return err
	}
	if c.Repositories != nil {
		if _, err := tx.Exec(ctx, "DELETE FROM repository_areas WHERE route=$1 AND principal=$2", route, principal); err != nil {
			return err
		}
		for _, r := range c.Repositories {
			if _, err := tx.Exec(ctx, "INSERT INTO repository_areas(route,principal,repository,area) VALUES($1,$2,$3,$4)", route, principal, strings.ToLower(r.Name), r.Area); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec(ctx, `UPDATE connector_accounts SET owner_context=jsonb_set(owner_context,'{area}',to_jsonb(mcp_area($1,$2))) WHERE id=split_part($1,'.',1) AND account=$2`, route, principal)
	return err
}

// sourceArea returns the area the owner or Pip gave the source of an item.
// None means that the owner kept it out of every area. Services added through
// one Google account share a stored record, but each has its own area, so never
// use the last one polled. A repository goes before its GitHub account.
func sourceArea(ctx context.Context, tx pgx.Tx, source, principal string, item wakeItem, shared string) (area string, none bool, err error) {
	if !strings.HasPrefix(principal, "mcp:") {
		return shared, false, nil
	}
	route := source
	switch agenttools.Provider(source) {
	case "github":
		repo, _, _ := strings.Cut(strings.ToLower(repositoryItem(item.Resource, item.Text)), "#")
		owner, _, ok := strings.Cut(repo, "/")
		if !ok {
			break
		}
		err := tx.QueryRow(ctx, `SELECT area FROM repository_areas WHERE route=$1 AND principal=$2 AND repository IN ($3,$4)
 ORDER BY repository=$3 DESC LIMIT 1`, route, principal, repo, owner+"/*").Scan(&area)
		if !errors.Is(err, pgx.ErrNoRows) {
			return area, err == nil && area == "", err
		}
	case "google":
		kind, _, _ := strings.Cut(item.Resource, ":")
		service := map[string]string{"mail": "gmail", "calendar": "calendar", "task": "tasks", "drive": "drive"}[kind]
		if service == "" {
			break
		}
		route += "." + service
		if err := tx.QueryRow(ctx, "SELECT mcp_area($1,$2)", route, principal).Scan(&shared); err != nil {
			return "", false, err
		}
	}
	if shared == "" {
		err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM mcp_area_choices WHERE route=$1 AND principal=$2 AND area='')", route, principal).Scan(&none)
	}
	return shared, none, err
}

// repositoryItem names the repository of a GitHub item, with its number if it
// has one. A checked notification carries it at the start of its text.
func repositoryItem(id, text string) string {
	if strings.Contains(id, "/") {
		return id
	}
	name, _, ok := strings.Cut(text, " · ")
	if repo, _, _ := strings.Cut(name, "#"); ok && repoName.MatchString(repo) && (repo == name || repoRef.MatchString(name)) {
		return name
	}
	return ""
}
