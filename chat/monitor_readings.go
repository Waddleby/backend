package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type webReading struct {
	Value    string `json:"value"`
	Unit     string `json:"unit"`
	Summary  string `json:"summary"`
	Evidence string `json:"evidence"`
	source   string
}

// The search adapter separately requires a completed live search. Be
// conservative about unsupported formats and unavailable inventory.
func (m WebMonitor) parse(text string) (webReading, bool) {
	var r webReading
	raw, source, ok := strings.Cut(strings.TrimSpace(text), "\n")
	source = strings.TrimSpace(source)
	u, err := url.Parse(source)
	if !ok || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(source) > 2048 || strings.ContainsAny(source, " \n\t") ||
		json.Unmarshal([]byte(raw), &r, json.RejectUnknownMembers(true)) != nil {
		return webReading{}, false
	}
	r.Value, r.Summary, r.Evidence = agenttools.OneLine(r.Value), agenttools.OneLine(r.Summary), agenttools.OneLine(r.Evidence)
	if !agenttools.Text(r.Value, 120) || !agenttools.Text(r.Summary, 320) || !agenttools.Text(r.Evidence, 160) ||
		len(strings.Fields(r.Evidence)) > 10 || strings.Contains(r.Summary+r.Evidence+r.Value, "://") || !strings.EqualFold(r.Unit, m.Unit) {
		return webReading{}, false
	}
	r.source = source
	switch m.Compare {
	case "available":
		return r, r.Value == "yes" || r.Value == "no"
	case "changed":
		return r, agenttools.ContainsReference(r.Evidence, r.Value)
	default:
		v, valid := agenttools.Measured(r.Value)
		limit, _ := agenttools.Measured(m.Threshold)
		return r, valid && agenttools.PriceEvidence(r.Evidence, m.Unit, source, v, limit)
	}
}

type monitorVerdict struct {
	level           int
	matches, notify bool
	reason          string
	interval        time.Duration
}

func (m WebMonitor) evaluate(r webReading, valid, previous bool, level int, now time.Time) monitorVerdict {
	v := monitorVerdict{level: min(8, level+1), reason: "unverified", interval: 24 * time.Hour}
	near := false
	if valid {
		v.reason = "outside_target"
		same := strings.EqualFold(strings.Join(strings.Fields(r.Value), " "), strings.Join(strings.Fields(m.Value), " "))
		switch m.Compare {
		case "available":
			v.matches = r.Value == "yes"
		case "changed":
			v.matches = m.Value != "" && !same
			if m.Value == "" {
				v.reason = "baseline"
			} else if same {
				v.reason = "unchanged"
			}
		default:
			value, _ := agenttools.Measured(r.Value)
			prior, known := agenttools.Measured(m.Value)
			same = known && value == prior
			target, _ := agenttools.Measured(m.Threshold)
			near = (value-target)*10 <= target && (target-value)*10 <= target
			switch m.Compare {
			case "below":
				v.matches = value < target
			case "above":
				v.matches = value > target
			case "at_most":
				v.matches = value <= target
			case "at_least":
				v.matches = value >= target
			}
		}
		if !same {
			v.level = 0
		}
		v.notify = v.matches && (!previous || m.Compare == "changed")
		if v.notify {
			v.reason = "matched"
		} else if v.matches {
			v.reason = "already_reported"
		}
	}
	// Pace by observed movement, proximity and time remaining. Quiet hours
	// affect delivery only. Checks still draw from ordinary scheduled capacity.
	switch {
	case !valid:
		v.interval = time.Duration(min(4, v.level)) * 24 * time.Hour
	case near || m.Ends.Sub(now) <= 48*time.Hour:
		v.interval = 6 * time.Hour
	case v.level >= 5:
		v.interval = 7 * 24 * time.Hour
	case v.level >= 2:
		v.interval = 3 * 24 * time.Hour
	case m.Value != "" && v.level == 0:
		v.interval = 12 * time.Hour
	}
	// Don't skip the entire final day because an older signal was stable.
	if until := m.Ends.Sub(now); v.interval >= until && until > time.Hour {
		v.interval = until - time.Hour
	}
	return v
}

func (j *Job) recordObservation(ctx context.Context, tx pgx.Tx, body string) (string, error) {
	if len(j.proposals) != 0 {
		return "", ErrWorkInvalid
	}
	if err := j.checkMonitor(ctx, tx); err != nil {
		if errors.Is(err, ErrWorkChanged) {
			j.reason = "superseded"
			return "NO_UPDATE", nil
		}
		return "", err
	}
	m := j.monitor
	var matched, held bool
	var level int
	var definition int64
	if err := tx.QueryRow(ctx, `SELECT matched,level,definition,
 EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=$1 AND outcome='deferred')
 FROM topic_monitors WHERE schedule_id=$1`, m.ID).Scan(&matched, &level, &definition, &held); err != nil {
		return "", err
	}
	observed := j.asOf
	if observed.Before(time.Now()) {
		observed = time.Now()
	}
	r, valid := m.parse(body)
	v := m.evaluate(r, valid, matched, level, observed)
	// A changed price still in range must replace a held alert. Otherwise
	// the freshness check would suppress the old amount at delivery and
	// the owner would never hear about the new one. No repeat after delivery.
	if held && v.matches && !v.notify && r.Value != m.Value {
		v.notify, v.reason = true, "matched"
	}
	j.reason = "monitor_" + v.reason
	value := m.Value
	if valid {
		value, matched = r.Value, v.matches
		if v.notify || !v.matches && m.Compare != "changed" {
			if err := withdrawMonitor(ctx, tx, m.ID); err != nil {
				return "", err
			}
		}
	} else {
		r = webReading{}
	}
	next := observed.Add(v.interval)
	var due *time.Time
	state := "active"
	if v.notify && !m.Repeat {
		state = "met"
	} else if next.Before(m.Ends) {
		due = &next
	}
	if _, err := tx.Exec(ctx, `INSERT INTO monitor_readings(run_id,schedule_id,observed_at,value,summary,source,matched,reason,definition)
 SELECT id,schedule_id,$2,$3,$4,$5,$6,$7,$8 FROM chat_schedule_runs WHERE turn_id=$1 AND outcome='running'`,
		j.id, observed, r.Value, r.Summary, r.source, v.matches, v.reason, definition); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE topic_monitors SET last_value=$2,matched=$3,level=$4,last_checked=$5,status=$6,reason=$7 WHERE schedule_id=$1`,
		m.ID, value, matched, v.level, observed, state, v.reason); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "UPDATE chat_schedules SET due_at=$2,rev=rev+1 WHERE id=$1", m.ID, due); err != nil {
		return "", err
	}
	if !v.notify {
		return "NO_UPDATE", nil
	}
	amount := strings.TrimSpace(m.Unit + " " + value)
	if m.Compare == "available" {
		amount = "Available"
	}
	return fmt.Sprintf("%s · %s\n%s\n%s", m.Title, amount, r.Summary, r.source), nil
}
