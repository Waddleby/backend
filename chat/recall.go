package chat

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

func (j *Job) role() turn.Role {
	switch {
	case j.probe != "":
		return j.probe
	case j.private != nil:
		return j.private.role
	case j.browse != nil:
		return turn.Jay
	case j.stage == turn.Investigate || j.critical || j.research || j.task != "":
		return turn.Kite
	case j.event:
		return turn.Wren
	case j.main && (j.interactive || j.callback != "" || j.resume != ""):
		return turn.Pip
	default:
		return turn.Robin
	}
}

// Named books are relative to this job. There is deliberately no tool that
// accepts a topic, user, attempt or account ID from the model.
func (j *Job) memoryScope() *turn.MemoryScope {
	if j.browse != nil || j.check != nil || j.setupRole != "" || j.file != nil || j.callback != "" || j.reviewID != "" || j.editingDocuments || j.research || j.grouped() || j.task != "" || !j.event && currentOnly(j.owner) {
		return nil
	}
	if j.private != nil {
		return j.private.scope()
	}
	scope := &turn.MemoryScope{Books: []string{"global"}, Categories: slices.Clone(noteCategories)}
	if j.event {
		// Event payloads cannot request a broader scope, even on escalation.
		scope.Categories = []string{"delivery"}
	} else if !j.main {
		scope.Books = append(scope.Books, "topic")
	}
	return scope
}

func (s *Store) recall(ctx context.Context, j *Job, attempt string) turn.Recall {
	scope := j.memoryScope()
	return func(q turn.MemoryQuery) (turn.MemoryPage, error) {
		denied := turn.MemoryPage{Status: "unavailable"}
		if scope == nil {
			return denied, nil
		}
		q.Query = strings.TrimSpace(q.Query)
		reading := q.Ref != ""
		area := ""
		// Topic turns inherit only their confirmed area. Main Chat can opt in
		// when the owner names the area. A read still needs a search receipt.
		explicit := j.main && j.interactive && j.task == "" && j.callback == "" && !j.event && !currentOnly(j.owner)
		if q.Area != "" {
			if !explicit || reading || !agenttools.AreaName(q.Area) || !agenttools.ContainsReference(j.owner, strings.ReplaceAll(q.Area, "_", " ")) {
				return denied, nil
			}
			area = q.Area
		}
		// Compare a new note with saved ones on the same subject. Reading them
		// for that is no source, so the receipts stay unopened.
		if q.Compare != "" && (!explicit || reading || q.Query != "" || q.Offset != 0 || len(q.Compare) > 1024) {
			return denied, nil
		}
		if j.event && len(j.events) == 1 {
			area = j.events[0].deliveryArea("")
		}
		if reading {
			if !ValidID(q.Ref) || q.Query != "" || q.Scope != "" || q.Category != "" || q.Offset != 0 {
				return denied, nil
			}
		} else if !slices.Contains(scope.Books, q.Scope) || q.Category != "" && !slices.Contains(scope.Categories, q.Category) ||
			q.Query == "" && q.Category == "" && q.Compare == "" || len(q.Query) > 160 || strings.ContainsRune(q.Query, 0) || q.Offset < 0 || q.Offset >= maxNotes {
			return denied, nil
		}
		// A short transaction serializes the read receipt with an edit,
		// cancellation, or completion. The RPC never holds a turn open.
		read, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		var result turn.MemoryPage
		err := s.withClock(read, "recall", func(tx pgx.Tx) error {
			if err := j.active(read, tx); err != nil {
				return err
			}
			var allowed bool
			if err := tx.QueryRow(read, `SELECT EXISTS(SELECT FROM inference_attempts WHERE id=$1 AND job_id=$2 AND lease_at=$3
                AND outcome='pending' AND disposition='')`, attempt, j.id, j.lease).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return ErrWorkChanged
			}
			result.Status = "unavailable"
			// A read needs either a ref returned by this attempt's search
			// or a concrete, revision-pinned handoff from its parent.
			if reading && !slices.Contains(scope.Refs, q.Ref) {
				if err := tx.QueryRow(read, `SELECT EXISTS(SELECT FROM memory_reads WHERE attempt=$1 AND ref=$2)`, attempt, q.Ref).Scan(&allowed); err != nil {
					return err
				}
				if !allowed {
					return nil
				}
			}
			seq := j.seq
			if seq == 0 {
				seq = 1 << 62
			}
			books := scope.Books
			if books == nil {
				books = []string{}
			}
			refs := scope.Refs
			if refs == nil {
				refs = []string{}
			}
			var allowedRefs []string
			if j.private != nil && j.private.section != "" {
				allowedRefs = j.private.refs
				if allowedRefs == nil {
					allowedRefs = []string{}
				}
			}
			category := q.Category
			if q.Compare != "" {
				category = "" // Only a hint. The older note can sit elsewhere.
			}
			rows, err := tx.Query(read, `WITH authorized AS MATERIALIZED (
                SELECT m.*,CASE WHEN t.is_chat THEN 'global' ELSE 'topic' END AS scope
                FROM memory_records m JOIN topics t ON t.id=m.book
                WHERE (t.is_chat OR t.id=$1 AND t.in_workspace)
                  AND (t.state='active' OR $2) AND m.after_seq<$3
                  AND (m.lesson<>'episode' OR $12 AND t.is_chat) AND NOT m.disputed
 AND (m.area='' OR m.area=topic_area($1) OR m.area=$11 OR ($12 AND $7<>'' AND EXISTS(SELECT FROM memory_reads mr WHERE mr.attempt=$13 AND mr.ref=m.ref)))
                  AND (m.expires_at IS NULL OR m.expires_at>now())
                  AND ($10::uuid[] IS NULL OR m.ref=ANY($10::uuid[]))
                  AND ((m.category=ANY($4::text[]) AND (CASE WHEN t.is_chat THEN 'global' ELSE 'topic' END)=ANY($5::text[]))
                       OR m.ref=ANY($6::uuid[]))
            ) SELECT ref::text,scope,category,origin,revision,observed_at,expires_at,corrected_at,cardinality(sources),
                content_key
              FROM authorized WHERE
              CASE WHEN $7<>'' THEN ref=nullif($7,'')::uuid ELSE
              scope=$8 AND ($9='' OR category=$9) END
              ORDER BY (origin='owner') DESC,observed_at DESC,ref`,
				j.topic, j.role() == turn.Owl, seq, scope.Categories, books, refs, q.Ref, q.Scope, category, allowedRefs, area, explicit, attempt)
			if err != nil {
				return err
			}
			items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (turn.MemoryItem, error) {
				var n turn.MemoryItem
				var at time.Time
				var expires, corrected *time.Time
				err := row.Scan(&n.Ref, &n.Scope, &n.Category, &n.Origin, &n.Revision, &at, &expires, &corrected, &n.Evidence, &n.Body)
				n.Corrected = correctedOn(corrected)
				n.Observed = at.UTC().Format(time.RFC3339)
				if expires != nil {
					n.Expires = expires.UTC().Format(time.RFC3339)
				}
				return n, err
			})
			if err != nil {
				return err
			}
			// Each notebook has at most 32 notes, so rank the authorized
			// bodies here instead of keeping an index of private text.
			subject := cmp.Or(q.Query, q.Compare)
			bodies := make([]string, len(items))
			for i := range items {
				if !reading && subject == "" {
					items[i].Body = ""
					continue
				}
				if err := content.Memory.Load(&items[i].Body); err != nil {
					return err
				}
				if !reading {
					bodies[i], items[i].Body = items[i].Body, ""
				}
			}
			if !reading {
				if subject != "" {
					var filtered []turn.MemoryItem
					for _, m := range agenttools.MatchNotes(subject, bodies) {
						item := items[m.Index]
						// One shared word in another section is a coincidence.
						if q.Compare != "" && m.Words < 2 && item.Category != q.Category {
							continue
						}
						item.Body = bodies[m.Index]
						filtered = append(filtered, item)
					}
					if len(filtered) == 0 && q.Compare == "" && q.Category == "" && len(items) > 0 {
						result.Sections = map[string]int{}
						for _, item := range items {
							result.Sections[item.Category]++
						}
					}
					items = filtered
				}
				items = items[min(q.Offset, len(items)):]
			}
			if len(items) == 0 {
				if reading {
					result.Status = "stale"
				} else {
					result.Status = "empty"
				}
				return nil
			}
			result.Status = "ok"
			if len(items) > 4 {
				items = items[:4]
				result.Next = q.Offset + 4
			}
			for _, item := range items {
				// A note whose text was returned counts as opened, so that an
				// edit also reaches this answer and anything saved from it.
				opened := reading || q.Query != ""
				if _, err := tx.Exec(read, `INSERT INTO memory_reads(attempt,ref,opened) VALUES($1,$2,$3)
                    ON CONFLICT(attempt,ref) DO UPDATE SET opened=memory_reads.opened OR excluded.opened`, attempt, item.Ref, opened); err != nil {
					return err
				}
			}
			result.Items = items
			return nil
		})
		if errors.Is(err, ErrWorkChanged) {
			return denied, nil
		}
		return result, err
	}
}

// Never deliver or act on a withdrawn revision, including a recovered answer.
func (j *Job) checkReads(ctx context.Context, tx pgx.Tx) error {
	if forgotten, err := j.forgottenSince(ctx, tx); err != nil {
		return err
	} else if forgotten {
		return errNewInput
	}
	if j.beside && len(j.proposals) == 0 {
		// Minutes of work are not redone because a note was reworded.
		return nil
	}
	if err := j.checkProfile(ctx, tx); err != nil {
		return err
	}
	if len(j.matterSnapshot) > 0 {
		latest, err := matterContext(ctx, tx, j.topic)
		if err != nil {
			return err
		}
		if !slices.Equal(j.matterSnapshot, latest[:min(len(latest), len(j.matterSnapshot))]) {
			return errNewInput
		}
	}
	if err := j.checkContacts(ctx, tx); err != nil {
		return err
	}
	if err := j.currentLinks(ctx, tx); err != nil {
		return err
	}
	if n := len(j.knowledgeSnapshot); n > 0 {
		latest, err := knowledgeContext(ctx, tx, j.topic)
		if err != nil {
			return err
		}
		if !slices.Equal(j.knowledgeSnapshot, latest[:min(n, len(latest))]) {
			// Refresh withdrawn context for a read-only answer. Never replay
			// a pending edit against records the owner has since changed.
			if len(j.proposals) == 0 {
				return errNewInput
			}
			return ErrWorkChanged
		}
	}
	if j.attempt == "" {
		return nil
	}
	if j.main {
		id, err := checkedConsult(ctx, tx, j.attempt, nil)
		if err != nil {
			return err
		}
		j.consulted = id
	}
	// The sync clock is locked here. Read the evidence once for all receipts,
	// not once for each.
	var stale bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM context_reads WHERE attempt=$1) AND EXISTS(
            SELECT source,signature FROM context_reads WHERE attempt=$1
            EXCEPT SELECT source,signature FROM owner_evidence WHERE source=ANY(ARRAY(SELECT source FROM context_reads WHERE attempt=$1)))
        OR EXISTS(SELECT FROM skill_reads r LEFT JOIN personal_skills s ON s.id=r.skill_id WHERE r.attempt=$1 AND (s.id IS NULL OR s.rev<>r.rev OR s.state<>'enabled'))
        OR EXISTS(SELECT FROM memory_reads r LEFT JOIN memory_records n ON n.ref=r.ref
        WHERE r.attempt=$1 AND r.opened AND (n.ref IS NULL OR n.disputed OR n.expires_at<=now()))
        OR EXISTS(SELECT FROM report_reads rr JOIN agent_jobs w ON w.id=rr.job_id
          WHERE rr.attempt=$1 AND (w.state<>'done' OR w.revision<>rr.revision OR w.expires_at<=now()
            OR EXISTS(SELECT FROM unnest(w.refs) ref WHERE NOT EXISTS
              (SELECT FROM memory_records m WHERE m.ref=ref.ref AND NOT m.disputed AND (m.expires_at IS NULL OR m.expires_at>now())))))`, pgx.QueryExecModeExec, j.attempt).Scan(&stale); err != nil {
		return err
	}
	if stale {
		return errNewInput
	}
	return nil
}
