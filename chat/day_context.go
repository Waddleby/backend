package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const dayPrefix = "day-context:"

func dayMode(ctx context.Context, tx pgx.Tx, local time.Time) (string, error) {
	var mode string
	err := tx.QueryRow(ctx, "SELECT day_mode($1::text::timestamp)", wall(local)).Scan(&mode)
	return mode, err
}

// Only a direct, quoted Main Chat instruction can override the inference.
// Bind the correction to the date the owner spoke, even across midnight.
func (j *Job) correctDay(ctx context.Context, tx pgx.Tx, policy SchedulePolicy, mode string) error {
	now := policy.now().In(policy.zone)
	if j.asOf.In(policy.zone).Format(time.DateOnly) != now.Format(time.DateOnly) {
		return ErrWorkChanged
	}
	return correctDay(ctx, tx, j.attentionRev, now, mode)
}

func correctDay(ctx context.Context, tx pgx.Tx, rev int64, now time.Time, mode string) error {
	tag, err := tx.Exec(ctx, `WITH edit AS (UPDATE attention_settings SET rev=rev+1 WHERE rev=$1 RETURNING rev)
    INSERT INTO day_context(day,owner_mode) SELECT $2::text::date,nullif($3,'auto') FROM edit
    ON CONFLICT(day) DO UPDATE SET owner_mode=excluded.owner_mode`, rev, now.Format(time.DateOnly), mode)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

const dayObjective = "Classify the owner's local day from the authorized calendar. Return only day classification JSON."

// A private job stores just the digest. Resolve calendar labels again at
// claim and at settlement so revocation or a moved event invalidates the job.
func dayEvidence(ctx context.Context, tx pgx.Tx, now time.Time) (string, []briefSource, error) {
	// Use the whole day so finishing a meeting cannot by itself trigger another model call.
	// A vacation in a work calendar counts outside work hours too.
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	events, err := calendarAppointments(ctx, tx, start, nextDayStart(now), "")
	if err != nil || len(events) == 0 {
		return "", nil, err
	}
	slices.SortStableFunc(events, func(a, b appointment) int { return a.start.Compare(b.start) })
	refs := make([]briefSource, 0, min(12, len(events)))
	for _, v := range events {
		kind := "timed"
		label := v.start.In(now.Location()).Format("15:04") + "–" + v.end.In(now.Location()).Format("15:04") + "  " + v.title
		if v.allDay {
			kind = "all_day"
			label = "All day  " + v.title
		} else if v.invited {
			kind = "invitation"
		}
		refs = append(refs, briefSource{fmt.Sprintf("S%d", len(refs)+1), kind, shortText(label, 180)})
		if len(refs) == 12 {
			break
		}
	}
	raw, err := json.Marshal(refs)
	return dayPrefix + now.Format(time.DateOnly) + ":" + fingerprint(string(raw)), refs, err
}

func (s *Store) assessDay(ctx context.Context, now time.Time) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		date := now.Format(time.DateOnly)
		if _, err := tx.Exec(ctx, "DELETE FROM day_context WHERE day<$1::text::date-7", date); err != nil {
			return false, err
		}
		key, refs, err := dayEvidence(ctx, tx, now)
		if err != nil {
			return false, err
		}
		var main, support string
		var fixed, unchanged, stale bool
		err = tx.QueryRow(ctx, `SELECT t.id::text,d.owner_mode IS NOT NULL,coalesce(d.evidence=$2,false),coalesce(d.support,''),
            EXISTS(SELECT FROM `+calendarAccounts+` a WHERE a.id IS NOT NULL AND NOT a.fresh)
            FROM topics t LEFT JOIN day_context d ON d.day=$1::text::date WHERE t.is_chat`, date, key).Scan(&main, &fixed, &unchanged, &support, &stale)
		if err != nil {
			return false, err
		}
		// Until every calendar was read and the current entries are judged, the
		// first day after a vacation is no return yet.
		if !stale && (key == "" || unchanged) {
			if _, err = tx.Exec(ctx, `INSERT INTO day_context(day,checked) VALUES($1::text::date,true)
             ON CONFLICT(day) DO UPDATE SET checked=true WHERE NOT day_context.checked`, date); err != nil {
				return false, err
			}
		}
		// Another event can move without ending a vacation, and an unread
		// calendar is no evidence that one was cancelled. Keep the mode while
		// its entry is still there or cannot be checked.
		supported := support != "" && slices.ContainsFunc(refs, func(r briefSource) bool { return daySupport(r) == support })
		held := !unchanged && support != "" && (supported || stale)
		if unchanged || held {
			_, err = tx.Exec(ctx, "UPDATE day_context SET valid_until=now() + interval '6 minutes' WHERE day=$1::text::date", date)
			if err != nil || unchanged || stale {
				return false, err
			}
		} else if _, err = tx.Exec(ctx, "UPDATE day_context SET inferred=NULL,evidence=NULL,valid_until=NULL,support='' WHERE day=$1::text::date AND evidence IS NOT NULL", date); err != nil {
			return false, err
		}
		if fixed || key == "" {
			return false, nil
		}
		// A calendar can return to the same evidence. Reuse only the validated
		// answer for this exact date and digest until its job expires.
		tag, err := tx.Exec(ctx, `UPDATE day_context d SET inferred=split_part(j.result,' ',1),support=split_part(j.result,' ',2),
          evidence=j.job_key,valid_until=now()+interval '6 minutes'
          FROM agent_jobs j WHERE d.day=$1::text::date AND d.owner_mode IS NULL
          AND j.job_key=$2 AND j.state='done' AND j.expires_at>now() AND j.result<>''`, date, key)
		if err != nil || tag.RowsAffected() != 0 {
			return false, err
		}
		var room bool
		if err = tx.QueryRow(ctx, `SELECT count(*)<3 AND NOT coalesce(bool_or(job_key=$1),false) FROM agent_jobs WHERE job_key LIKE $2`, key, dayPrefix+date+":%").Scan(&room); err != nil || !room {
			return false, err
		}
		end := nextDayStart(now)
		return queuePlanner(ctx, tx, main, "morning", key, dayObjective, []briefSource{}, now.Add(10*time.Minute), end)
	})
}

func (p *privateJob) resolveDay(ctx context.Context, tx pgx.Tx, now time.Time) error {
	key, refs, err := dayEvidence(ctx, tx, now)
	if err != nil {
		return err
	}
	if key != p.key {
		return ErrWorkChanged
	}
	p.inputs, err = json.Marshal(refs)
	return err
}

func dayAnswer(raw string, refs []briefSource) (mode, source string, err error) {
	var answer struct {
		Mode   string `json:"mode"`
		Source string `json:"source"`
	}
	if json.Unmarshal([]byte(raw), &answer, json.RejectUnknownMembers(true)) != nil {
		return "", "", ErrWorkInvalid
	}
	if answer.Mode == "ordinary" && answer.Source == "" {
		return answer.Mode, answer.Source, nil
	}
	idx := slices.IndexFunc(refs, func(r briefSource) bool { return r.ID == answer.Source })
	if idx < 0 {
		return "", "", ErrWorkInvalid
	}
	switch answer.Mode {
	case "off", "vacation":
		if refs[idx].Kind != "all_day" {
			return "", "", ErrWorkInvalid
		}
	case "busy":
		timed := 0
		for _, r := range refs {
			if r.Kind != "all_day" {
				timed++
			}
		}
		if timed < 3 || refs[idx].Kind == "all_day" {
			return "", "", ErrWorkInvalid
		}
	case "travel":
	default:
		return "", "", ErrWorkInvalid
	}
	return answer.Mode, answer.Source, nil
}
func (p *privateJob) finishDay(ctx context.Context, tx pgx.Tx, now time.Time, raw string) (string, error) {
	key, refs, err := dayEvidence(ctx, tx, now)
	if err != nil {
		return "", err
	}
	if key != p.key {
		return "", ErrWorkChanged
	}
	mode, source, err := dayAnswer(raw, refs)
	if err != nil {
		return "", err
	}
	// The answer names one validated entry. A busy day rests on several.
	support := ""
	if i := slices.IndexFunc(refs, func(r briefSource) bool { return r.ID == source }); i >= 0 && mode != "busy" {
		support = daySupport(refs[i])
	}
	_, err = tx.Exec(ctx, `INSERT INTO day_context(day,inferred,evidence,valid_until,support)
        VALUES($1::text::date,$2,$3,now()+interval '6 minutes',$4)
        ON CONFLICT(day) DO UPDATE SET inferred=excluded.inferred,evidence=excluded.evidence,valid_until=excluded.valid_until,support=excluded.support
        WHERE day_context.owner_mode IS NULL`, now.Format(time.DateOnly), mode, key, support)
	return strings.TrimSpace(mode + " " + support), err
}

// daySupport identifies an entry without its position in the day.
func daySupport(r briefSource) string { return fingerprint(r.Kind + ":" + r.Label) }

func (p *privateJob) classifiesDay() bool { return strings.HasPrefix(p.key, dayPrefix) }
