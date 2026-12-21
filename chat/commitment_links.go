package chat

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type CommitmentSource struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Title string `json:"title,omitempty"`
	ID    string `json:"id,omitempty"`
	Ref   string `json:"ref,omitempty"`
	Rev   int64  `json:"rev,omitzero"`
}

var githubWork = regexp.MustCompile(`https://github\.com/([a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+)/(?:issues|pull)/([1-9][0-9]*)\b`)

func githubNotification(raw string) string {
	for _, kind := range []string{"issues", "pulls"} {
		repo, n, ok := strings.Cut(strings.TrimPrefix(raw, "https://api.github.com/repos/"), "/"+kind+"/")
		if ok && strings.HasPrefix(raw, "https://api.github.com/repos/") && repoRef.MatchString(repo+"#"+n) {
			return "github/" + strings.ToLower(repo) + "#" + n
		}
	}
	return ""
}
func workReference(text string) string {
	key := issueRef(text)
	for _, m := range githubWork.FindAllStringSubmatch(text, -1) {
		next := "github/" + strings.ToLower(m[1]) + "#" + m[2]
		if key != "" && key != next {
			return ""
		}
		key = next
	}
	return key
}
func addCommitmentSource(ctx context.Context, tx pgx.Tx, id, message, kind, ref, event string) error {
	_, err := tx.Exec(ctx, `INSERT INTO commitment_sources(commitment,message,kind,ref,event) VALUES ($1,$2,$3,$4,nullif($5,'')::uuid) ON CONFLICT DO NOTHING`, id, message, kind, ref, event)
	return err
}

// Only the owner sees the source timeline. Re-read current assignment titles.
const trailFields = `jsonb_build_object('trail', (
 SELECT jsonb_agg(jsonb_strip_nulls(to_jsonb(e))) FROM (
 SELECT 'origin' AS kind,s.kind AS label,nullif(s.ref,'') AS ref,s.message::text AS id,NULL::text AS title,NULL::bigint AS rev
 FROM commitment_sources s JOIN messages m ON m.id=s.message
 WHERE (s.commitment=c.id OR s.commitment IN(SELECT child FROM commitment_merges WHERE parent=c.id)) AND m.erased_at IS NULL
 UNION ALL SELECT 'assignment',a.source,a.ref,a.id,a.title||coalesce(' · Due '||a.due,''),NULL
 FROM commitment_assignments a WHERE a.commitment=c.id
 UNION ALL SELECT 'merged','Combined commitment',NULL,k.id::text,k.title,k.revision
 FROM commitment_merges j JOIN chat_commitments k ON k.id=j.child WHERE j.parent=c.id
 UNION ALL SELECT 'separate','Kept separate',NULL,k.assignment,NULL,NULL
 FROM commitment_choices k WHERE k.commitment=c.id AND NOT k.linked
 ORDER BY kind,id LIMIT 32) e))`

type workTerms struct {
	ref   string
	words []string
}

func termsForWork(text string) workTerms {
	words := strings.Fields(strings.ToLower(text))
	kept := words[:0]
	for _, word := range words {
		word = strings.Trim(word, " .,:;!?()")
		if len(word) >= 3 {
			kept = append(kept, word)
		}
	}
	slices.Sort(kept)
	return workTerms{workReference(text), slices.Compact(kept)}
}

// Shared words nominate candidates only. They never close or merge work.
func (a workTerms) related(b workTerms) bool {
	if a.ref != "" && b.ref != "" {
		return a.ref == b.ref
	}
	// Count distinct shared terms with a single pass over the sorted titles.
	need := max(2, (max(len(a.words), len(b.words))+1)/2)
	for len(a.words) >= need && len(b.words) >= need {
		switch strings.Compare(a.words[0], b.words[0]) {
		case -1:
			a.words = a.words[1:]
		case 1:
			b.words = b.words[1:]
		default:
			need--
			if need == 0 {
				return true
			}
			a.words, b.words = a.words[1:], b.words[1:]
		}
	}
	return false
}

func (w *Workspace) suggestConnections() {
	// A title can be compared against every open commitment in this snapshot.
	var index map[string]workTerms
	terms := func(title string) workTerms {
		if t, ok := index[title]; ok {
			return t
		}
		if index == nil {
			index = make(map[string]workTerms, len(w.Commitments)+len(w.Assignments))
		}
		t := termsForWork(title)
		index[title] = t
		return t
	}
	var nodes map[string]*MatterNode
	for i := range w.Commitments {
		c := &w.Commitments[i]
		if c.State != "waiting" && c.State != "due" {
			continue
		}
		hidden := map[string]bool{}
		refs := map[string]bool{}
		var title strings.Builder
		title.WriteString(c.Title)
		for _, e := range c.Trail {
			if e.Kind == "separate" {
				hidden[e.ID] = true
			}
			if e.Ref != "" {
				refs[e.Ref] = true
				title.WriteString(" " + e.Ref)
			}
		}
		own := terms(title.String())
		for _, a := range w.Assignments {
			if len(c.Trail) >= 24 {
				break
			}
			if !hidden[a.ID] && own.related(terms(a.Title)) {
				c.Trail = append(c.Trail, CommitmentSource{Kind: "suggestion", Label: a.Source, Title: a.Title, ID: a.ID})
			}
		}
		if len(refs) > 0 && len(w.Reports) > 0 {
			if nodes == nil {
				nodes = make(map[string]*MatterNode, len(w.Nodes))
				for k := range w.Nodes {
					nodes[w.Nodes[k].ID] = &w.Nodes[k]
				}
			}
			for _, r := range w.Reports {
				if len(c.Trail) >= 28 {
					break
				}
				node := nodes[r.Issue]
				if !r.Duplicate && node != nil && node.Topic == c.Topic && (refs[node.Ref] || refs["github/"+strings.ToLower(node.Ref)]) {
					c.Trail = append(c.Trail, CommitmentSource{Kind: "report", Label: node.Source, Title: r.Summary, ID: r.ID})
				}
			}
		}
		for _, other := range w.Commitments {
			if len(c.Trail) >= 32 {
				break
			}
			if other.ID != c.ID && c.Topic == other.Topic && other.State == "waiting" && other.WaitingOn == c.WaitingOn && other.WriteID == "" && other.Source == "" && own.related(terms(other.Title)) {
				c.Trail = append(c.Trail, CommitmentSource{Kind: "possible", Label: "Possible duplicate", Title: other.Title, ID: other.ID, Rev: other.Rev})
			}
		}
	}
}

func (c WorkChange) connectCommitment(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || !ValidID(c.Target) || c.Answer == "" || c.Title != "" || c.At != "" || c.Cooldown != "" || c.Rev < 1 {
		return ErrWorkInvalid
	}
	var topic, who string
	err := tx.QueryRow(ctx, `SELECT topic_id::text,waiting_on FROM chat_commitments WHERE id=$1 AND revision=$2 AND state IN ('waiting','due') FOR UPDATE`, c.Target, c.Rev).Scan(&topic, &who)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	switch c.Status {
	case "link", "separate":
		if len(c.Answer) != 32 || c.Restore != 0 {
			return ErrWorkInvalid
		}
		// A previous, completed obligation no longer owns a live assignment.
		if _, err = tx.Exec(ctx, `DELETE FROM commitment_choices k USING chat_commitments old WHERE k.assignment=$1 AND old.id=k.commitment AND old.state IN ('done','cancelled')`, c.Answer); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO commitment_choices(commitment,assignment,linked)
 SELECT $1,id,$3 FROM commitment_assignments WHERE id=$2 AND (commitment IS NULL OR commitment=$1)
 ON CONFLICT(commitment,assignment) DO UPDATE SET linked=excluded.linked`, c.Target, c.Answer, c.Status == "link")
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
	case "merge":
		if !ValidID(c.Answer) || c.Answer == c.Target || c.Restore <= 0 {
			return ErrWorkInvalid
		}
		// Never silence a sent-message follow-up, a dependency or another watch.
		tag, err := tx.Exec(ctx, `INSERT INTO commitment_merges(parent,child,prior,child_rev)
 SELECT $1,k.id,k.state,k.revision+1 FROM chat_commitments k WHERE k.id=$2 AND k.topic_id=$3 AND k.revision=$4 AND k.waiting_on=$5
 AND k.state='waiting' AND k.write_id IS NULL AND k.source='' AND k.notice_id IS NULL
 AND NOT EXISTS(SELECT FROM commitment_merges WHERE parent=k.id)
 AND NOT EXISTS(SELECT FROM commitment_assignments WHERE commitment=k.id)
 AND NOT EXISTS(SELECT FROM task_plans WHERE k.id=ANY(requires))`, c.Target, c.Answer, topic, c.Restore, who)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		if err = changeCommitment(ctx, tx, c.Answer, c.Restore, "cancel_commitment", ""); err != nil {
			return err
		}
	case "split":
		if !ValidID(c.Answer) || c.Restore <= 0 {
			return ErrWorkInvalid
		}
		tag, err := tx.Exec(ctx, `WITH removed AS (DELETE FROM commitment_merges WHERE parent=$1 AND child=$2 AND child_rev=$3 RETURNING *)
 UPDATE chat_commitments k SET state=removed.prior,revision=revision+1,updated_at=now() FROM removed
 WHERE k.id=removed.child AND k.revision=removed.child_rev AND k.state='cancelled'
 AND NOT EXISTS(SELECT FROM chat_commitments other WHERE other.topic_id=k.topic_id AND lower(other.title)=lower(k.title) AND other.state IN ('waiting','due'))`, c.Target, c.Answer, c.Restore)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
	default:
		return ErrWorkInvalid
	}
	_, err = tx.Exec(ctx, "UPDATE chat_commitments SET revision=revision+1,updated_at=now() WHERE id=$1", c.Target)
	return err
}
