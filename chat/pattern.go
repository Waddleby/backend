package chat

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
)

// One small statistical summary per device and local period. We never
// promote a local prediction to a training label. Only a fresh, explicit
// silent model decision can increase confidence.
type pattern struct {
	Kind                      string
	Count                     int
	Center, Variance, Changes float64
	First, Last               time.Time
	Memory                    int64
}

// An on transition and the off transition that follows are distinct
// observations, even when both normally occur in the same period.
func patternSlot(at time.Time, zone *time.Location, kind string) int {
	slot := at.In(zone).Hour() / 6
	if kind == "light-off" {
		slot += 4
	}
	return slot
}

func (p pattern) predict(v connector.Sample, at time.Time, memory int64) string {
	if p.Count == 0 || p.Memory != memory || p.Kind != v.Kind || at.Sub(p.Last) > 7*24*time.Hour {
		return "learning"
	}
	if !at.After(p.Last) {
		return "out_of_order"
	}
	if p.Count < 5 || at.Sub(p.First) < 24*time.Hour {
		return "learning"
	}
	// Bound the effect of variance. An erratic device cannot make a large
	// excursion ordinary by widening its own range.
	var floor, ceiling float64
	switch v.Kind {
	case "light-on", "light-off":
	case "celsius":
		floor, ceiling = .3, 1.25
	case "fahrenheit":
		floor, ceiling = .54, 2.25
	case "humidity":
		floor, ceiling = 1, 4
	case "illuminance":
		floor, ceiling = 2, max(5, min(100, p.Center*.15))
	default:
		return "learning"
	}
	limit := max(floor, min(ceiling, 3*math.Sqrt(p.Variance)))
	if math.Abs(v.Low-p.Center) > limit || math.Abs(v.High-p.Center) > limit || float64(v.Changes) > max(3, p.Changes*3) {
		return "unusual"
	}
	if at.Sub(p.Last) >= 24*time.Hour {
		return "recheck"
	}
	return "familiar"
}

func (p pattern) observe(v connector.Sample, at time.Time, memory int64) pattern {
	if !at.After(p.Last) {
		return p
	}
	value := (v.Low + v.High) / 2
	if p.Count == 0 || p.Memory != memory || p.Kind != v.Kind || at.Sub(p.Last) > 7*24*time.Hour {
		return pattern{Kind: v.Kind, Count: 1, Center: value, First: at, Last: at, Changes: float64(v.Changes), Memory: memory}
	}
	p.Count = min(p.Count+1, 1_000_000)
	weight := 1 / float64(min(p.Count, 12))
	delta := value - p.Center
	p.Variance = (1 - weight) * (p.Variance + weight*delta*delta)
	p.Center += weight * delta
	p.Changes += weight * (float64(v.Changes) - p.Changes)
	p.Last = at
	return p
}

func readPattern(ctx context.Context, tx pgx.Tx, account, resource string, slot int) (pattern, error) {
	var p pattern
	err := tx.QueryRow(ctx, "SELECT stats FROM wake_patterns WHERE account=$1 AND resource=$2 AND slot=$3", account, resource, slot).Scan(&p)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return p, err
}

const watchedEntity = `EXISTS(SELECT FROM home_watches h,unnest(h.conditions||ARRAY(SELECT jsonb_array_elements_text(h.routine->'guards'))||ARRAY(SELECT jsonb_array_elements_text(h.routine->'unless'))||ARRAY[h.routine->>'transition']) x WHERE NOT h.paused AND h.account=e.account
    AND (h.expires IS NULL OR h.expires>now()) AND split_part(x,' ',1)=e.resource_id)`

func (s *Store) considerPattern(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var account, resource string
	var sample connector.Sample
	var memory int64
	var at time.Time
	var protected bool
	err := tx.QueryRow(ctx, `SELECT e.account,e.resource_id,e.sample,e.observed_at,m.version,
 e.priority OR e.critical OR e.watch_id IS NOT NULL OR p.choice<>'' OR `+matchingRule+`<>'' OR w.reason<>''
 OR `+linkedEvent+` OR `+recentMiss+` OR EXISTS(SELECT FROM chat_commitments c WHERE `+matchingCommitment+`)
 OR `+watchedEntity+`
 FROM connector_events e JOIN wake_preferences p USING(id) JOIN wake_status w USING(id)
 JOIN chat_memory m ON m.chat_id=(SELECT id FROM topics WHERE is_chat)
 WHERE e.id=$1 AND e.connector='homeassistant' AND e.state='queued' AND e.triage='pending' AND e.sample IS NOT NULL`, id).Scan(&account, &resource, &sample, &at, &memory, &protected)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !sample.Valid() || strings.HasPrefix(sample.Kind, "light-") != strings.HasPrefix(resource, "light.") || !strings.HasPrefix(resource, "light.") && !strings.HasPrefix(resource, "sensor.") {
		return false, nil
	}
	baseline, err := readPattern(ctx, tx, account, resource, patternSlot(at, s.schedule.zone, sample.Kind))
	if err != nil {
		return false, err
	}
	hint := baseline.predict(sample, at, memory)
	if protected {
		hint = "protected"
	}
	if _, err = tx.Exec(ctx, "UPDATE connector_events SET pattern=$2,examples=$3 WHERE id=$1", id, hint, baseline.Count); err != nil {
		return false, err
	}
	// Observe changes neither the configured scorer path nor the
	// assessment input. The prediction exists only in the local report.
	if s.triage.Patterns != "adaptive" {
		return false, nil
	}
	if hint == "familiar" {
		_, err = tx.Exec(ctx, `UPDATE connector_events SET triage='local',triage_at=now(),state='silent',reason='familiar',body='',finished_at=now(),counted=false,
    explanation='This change fits the recent range for this time of day. Earlier checks needed no update.' WHERE id=$1`, id)
		if err != nil {
			return false, err
		}
		return true, recordNotice(ctx, tx, id, "event", "silent", "familiar", nil)
	}
	// A departure, an explicit watch or a daily resample must reach Wren
	// even when the optional screening service would discard the item.
	if hint != "learning" {
		_, err = tx.Exec(ctx, "UPDATE connector_events SET triage='local',triage_at=now() WHERE id=$1", id)
		return true, err
	}
	return false, nil
}

func (s *Store) learnPattern(ctx context.Context, tx pgx.Tx, j *Job, item wakeItem, reason string) error {
	if item.sample == nil || item.Observed == nil || item.connector != "homeassistant" || item.pattern == "" || item.pattern == "protected" || item.pattern == "out_of_order" {
		return nil
	}
	slot := patternSlot(*item.Observed, s.schedule.zone, item.sample.Kind)
	if reason != "no_update" {
		_, err := tx.Exec(ctx, "DELETE FROM wake_patterns WHERE account=$1 AND resource=$2 AND slot=$3", item.account, item.Resource, slot)
		return err
	}
	p, err := readPattern(ctx, tx, item.account, item.Resource, slot)
	if err != nil {
		return err
	}
	p = p.observe(*item.sample, *item.Observed, j.memoryVersion)
	_, err = tx.Exec(ctx, `INSERT INTO wake_patterns(account,resource,slot,stats) VALUES($1,$2,$3,$4)
 ON CONFLICT(account,resource,slot) DO UPDATE SET stats=excluded.stats,updated_at=now()`, item.account, item.Resource, slot, p)
	return err
}
