package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// The snapshot never leaves the worker. Lookups return short, read-only
// observations and per-job handles. A model cannot supply a provider ID,
// a principal, a revision, or a destination to the write path.
type investigation struct {
	job         string
	accounts    []connector.Account
	generations map[string]int64
	offered     map[string]connector.Evidence
	reads       int
}

// Wren can flag a genuinely contradictory sequence. A long batch or
// an urgent event alone is never sufficient. Check that the scoped snapshot
// can actually support a multi-record comparison before requesting Max.
func (j *Job) complexInvestigation() bool {
	if j.stage != turn.Investigate || j.investigation == nil || len(j.events) == 0 {
		return false
	}
	first := j.events[0]
	if !first.conflicting {
		return false
	}
	additional := 0
	if first.Previous != "" {
		additional++
	}
	for _, a := range j.investigation.accounts {
		for _, r := range a.Resources {
			if a.ID == first.connector && r.ID == first.Resource {
				continue
			}
			additional++
			if additional >= 2 {
				return true
			}
		}
	}
	return false
}

func newInvestigation(ctx context.Context, tx pgx.Tx, j *Job, floor int64, history bool) (*investigation, error) {
	// Limit home context to the household count and recent admitted sensor
	// or control edges. Interactive access to the full inventory stays separate.
	rows, err := tx.Query(ctx, `SELECT a.id,a.account,a.operations,
		jsonb_agg(r.observation ORDER BY r.resource)
        FROM connector_accounts a JOIN investigation_resources r ON r.source=a.id
        WHERE r.fresh AND r.enabled AND (a.id<>'homeassistant' OR r.resource='zone.home' OR (
		  split_part(r.resource,'.',1) IN ('binary_sensor','sensor','light','switch','fan','lock','cover','climate','valve','update','repair','alarm_control_panel')
		  AND EXISTS(SELECT FROM connector_events e WHERE e.connector=a.id AND e.account=a.account
		   AND e.resource_id=r.resource AND e.resource_version=r.version AND e.received_at>now()-interval '24 hours')))
		GROUP BY a.id ORDER BY a.id`)
	if err != nil {
		return nil, err
	}
	accounts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (connector.Account, error) {
		var a connector.Account
		err := row.Scan(&a.ID, &a.User, &a.Operations, &a.Resources)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	if history {
		rows, err := tx.Query(ctx, `SELECT m.id::text,e.seq,left(m.body,320)
			FROM messages m JOIN chat_entries e ON e.message_id=m.id
			WHERE m.topic_id=$1 AND e.seq>$2 AND m.author='owner' AND m.erased_at IS NULL
			AND m.modality='text' AND m.call_id IS NULL AND NOT e.memory_command AND NOT e.private_input AND e.state='completed'
			ORDER BY e.seq DESC LIMIT 50`, j.topic, floor)
		if err != nil {
			return nil, err
		}
		messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (connector.Resource, error) {
			var r connector.Resource
			var seq int64
			err := row.Scan(&r.ID, &seq, &r.State)
			r.Version = strconv.FormatInt(seq, 10)
			return r, err
		})
		if err != nil {
			return nil, err
		}
		if len(messages) > 0 {
			accounts = append(accounts, connector.Account{ID: "history", User: j.topic, Resources: messages})
		}
	}
	i := &investigation{job: j.id, accounts: accounts, offered: make(map[string]connector.Evidence)}
	if first := j.events[0]; first.connector == "google" {
		if err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_object_agg(reference,generation),'{}') FROM booking_findings WHERE account=$1 AND mode<>'off'`, first.account).Scan(&i.generations); err != nil {
			return nil, err
		}
	}
	return i, nil
}

func evidenceOf(a connector.Account, r connector.Resource) connector.Evidence {
	return connector.Evidence{Source: a.ID, Account: a.User, Resource: r.ID, Version: r.Version}
}

func (i *investigation) handle(e connector.Evidence) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{i.job, e.Source, e.Account, e.Resource, e.Version}, "\x00")))
	return "e_" + hex.EncodeToString(sum[:12])
}

// A restart cannot turn an unobserved item into an accepted citation. Store
// only hashes of the rows returned, and recompute against current revisions.
func (i *investigation) restore(reads []string) bool {
	seen := make(map[string]bool, len(reads))
	for _, h := range reads {
		seen[h] = true
	}
	for _, a := range i.accounts {
		for _, r := range a.Resources {
			e := evidenceOf(a, r)
			if h := i.handle(e); seen[h] {
				i.offered[h] = e
			}
		}
	}
	return len(i.offered) == len(seen)
}

func (i *investigation) resource(e connector.Evidence) (connector.Account, connector.Resource, bool) {
	for _, a := range i.accounts {
		if a.ID != e.Source || a.User != e.Account {
			continue
		}
		for _, r := range a.Resources {
			if r.ID == e.Resource && r.Version == e.Version {
				return a, r, true
			}
		}
	}
	return connector.Account{}, connector.Resource{}, false
}

func (i *investigation) search(q turn.SnapshotQuery) (turn.SnapshotPage, map[string]connector.Evidence, error) {
	var empty turn.SnapshotPage
	if i.reads >= 12 || strings.TrimSpace(strings.ReplaceAll(q.Query, "_", " ")) == "" || strings.ContainsRune(q.Query, 0) {
		return empty, nil, ErrWorkInvalid
	}
	i.reads++
	for _, a := range i.accounts {
		if a.ID != q.Source {
			continue
		}
		page, err := a.Search(q)
		if err != nil {
			return empty, nil, err
		}
		if len(page.Entities) > 8 {
			page.Entities = page.Entities[:8]
			page.Next = q.Offset + len(page.Entities)
		}
		// Search preserves snapshot order. Walk the resources once to
		// resolve revisions, without exposing actions or account credentials.
		found := make(map[string]connector.Evidence, len(page.Entities))
		pos := 0
		for _, r := range a.Resources {
			if pos == len(page.Entities) {
				break
			}
			if page.Entities[pos].ID != r.ID {
				continue
			}
			e := evidenceOf(a, r)
			h := i.handle(e)
			found[h] = e
			page.Entities[pos] = turn.SnapshotItem{ID: r.ID, State: r.State, Citation: h}
			if a.ID == "history" {
				page.Entities[pos].ID = "earlier owner message"
			}
			pos++
		}
		return page, found, nil
	}
	return empty, nil, errors.New("source unavailable")
}

// The NATS runner serializes calls. A read must belong to the same active
// attempt and memory generation before any observations can leave the worker.
func (s *Store) investigationLookup(ctx context.Context, j *Job) turn.Lookup {
	return func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		page, found, err := j.investigation.search(q)
		if err != nil {
			return turn.SnapshotPage{}, err
		}
		handles := make([]string, 0, len(found))
		members := make([]connector.Evidence, 0, len(found))
		for h, e := range found {
			handles = append(handles, h)
			members = append(members, e)
		}
		tag, err := s.db.Exec(ctx, `UPDATE inference_attempts i SET inputs=jsonb_set(inputs,'{reads}',coalesce(inputs->'reads','[]')||to_jsonb($2::text[]))
			WHERE i.id=$1 AND i.kind='investigate' AND i.disposition='' AND i.lease_at>now()-interval '3 minutes'
			AND EXISTS(SELECT FROM connector_events e WHERE e.id=i.job_id AND e.state='running' AND e.started_at=i.lease_at)
			AND EXISTS(SELECT FROM chat_memory WHERE chat_id=$3 AND version=$4) AND NOT (SELECT paused FROM chat_automation)
			AND NOT EXISTS(SELECT FROM jsonb_array_elements($5::jsonb) x WHERE
			   CASE WHEN x->>'source'='history' THEN NOT EXISTS(
			     SELECT FROM messages m WHERE m.id::text=x->>'resource' AND m.erased_at IS NULL)
			   ELSE NOT EXISTS(
			     SELECT FROM investigation_resources r WHERE r.source=x->>'source' AND r.account=x->>'account'
			     AND r.resource=x->>'resource' AND r.version=x->>'version' AND r.enabled AND r.fresh) END)`,
			j.attempt, handles, j.topic, j.memoryVersion, members)
		if err != nil {
			return turn.SnapshotPage{}, err
		}
		if tag.RowsAffected() != 1 {
			return turn.SnapshotPage{}, ErrWorkChanged
		}
		maps.Copy(j.investigation.offered, found)
		return page, nil
	}
}
