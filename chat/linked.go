package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Linked lists what Pip filed without a screen of its own: the area of each
// account and the kind of day. Origin says who decided, so the owner can tell
// a guess from their own choice.
type Linked struct {
	Day      LinkedDay       `json:"day"`
	Accounts []LinkedAccount `json:"accounts"`
}

// LinkedDay is owner (corrected today), calendar (Detail names the entry),
// holiday, previous (follows a vacation) or hours.
type LinkedDay struct {
	Mode   string `json:"mode"`
	Origin string `json:"origin"`
	Detail string `json:"detail,omitempty"`
}

// LinkedAccount is owner, learned or none. An owner can also keep an account
// out of every area, which leaves Area empty. Repositories is present for
// GitHub, where a repository or an owner can have an area of its own.
type LinkedAccount struct {
	ID           string                      `json:"id"`
	Area         string                      `json:"area"`
	Origin       string                      `json:"origin"`
	Repositories []agenttools.RepositoryArea `json:"repositories,omitzero"`
}

// Name an account by its route only. The identity behind it never reaches a
// client. Two identities for one route are ambiguous until the next check.
const linkedAccounts = `(SELECT route,min(principal) AS principal FROM (
  SELECT route,principal FROM mcp_polls WHERE route !~ '^(weather|sbb|maps|holidays|feeds)_[0-9a-f]{16}$'
  UNION SELECT c.route,c.principal FROM (SELECT route,principal FROM mcp_area_choices UNION SELECT route,principal FROM repository_areas) c WHERE NOT EXISTS(SELECT FROM mcp_polls p WHERE p.route=c.route)
 ) known GROUP BY route HAVING count(*)=1)`

func (s *Store) Linked(ctx context.Context) (*Linked, error) {
	now := s.schedule.now().In(s.schedule.zone)
	var view Linked
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT k.route,mcp_area(k.route,k.principal),CASE WHEN c.route IS NOT NULL THEN 'owner'
          WHEN mcp_area(k.route,k.principal)<>'' THEN 'learned' ELSE 'none' END,
          CASE WHEN k.route LIKE 'github\_%' THEN (SELECT coalesce(jsonb_agg(jsonb_build_object('name',r.repository,'area',r.area) ORDER BY r.repository),'[]')
           FROM repository_areas r WHERE r.route=k.route AND r.principal=k.principal) END
          FROM `+linkedAccounts+` k LEFT JOIN mcp_area_choices c USING(route,principal) ORDER BY k.route`)
		if err != nil {
			return err
		}
		if view.Accounts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LinkedAccount]); err != nil {
			return err
		}
		view.Day, err = linkedDay(ctx, tx, now)
		return err
	})
	return &view, err
}

func linkedDay(ctx context.Context, tx pgx.Tx, now time.Time) (LinkedDay, error) {
	var d LinkedDay
	var support string
	var corrected, inferred, workday bool
	err := tx.QueryRow(ctx, `SELECT day_mode($1::text::timestamp),d.owner_mode IS NOT NULL,
        coalesce(d.inferred=day_mode($1::text::timestamp),false),coalesce(d.support,''),
        (ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM $1::text::timestamp)::int]=ANY(a.days)
        FROM attention_settings a LEFT JOIN day_context d ON d.day=$1::text::timestamp::date`, wall(now)).Scan(&d.Mode, &corrected, &inferred, &support, &workday)
	if err != nil {
		return d, err
	}
	switch {
	case corrected:
		d.Origin = "owner"
	case inferred:
		d.Origin = "calendar"
		// The stored fingerprint names no entry. Find it in today's calendar.
		_, refs, err := dayEvidence(ctx, tx, now)
		if err != nil {
			return d, err
		}
		if i := slices.IndexFunc(refs, func(r briefSource) bool { return support != "" && daySupport(r) == support }); i >= 0 {
			d.Detail = strings.TrimPrefix(refs[i].Label, "All day ")
		}
	case d.Mode == "vacation" || d.Mode == "returning":
		d.Origin = "previous"
	case d.Mode == "off" && workday:
		d.Origin = "holiday"
	default:
		d.Origin = "hours"
	}
	return d, nil
}

// assignOwner applies a choice made in the settings. The worker resolves the
// identity itself, so a client can only name an account it can already see.
func assignOwner(ctx context.Context, tx pgx.Tx, rev int64, c agenttools.AttentionEdit, policy SchedulePolicy) error {
	if !c.Valid() {
		return ErrWorkInvalid
	}
	if c.Mode == "today" {
		return correctDay(ctx, tx, rev, policy.now().In(policy.zone), c.Area)
	}
	if c.Repositories != nil && agenttools.Provider(c.Account) != "github" {
		return ErrWorkInvalid
	}
	var principal string
	var before []string
	err := tx.QueryRow(ctx, `SELECT k.principal,ARRAY(SELECT area FROM mcp_area_choices WHERE route=k.route AND principal=k.principal
        UNION SELECT area FROM repository_areas WHERE route=k.route AND principal=k.principal)
        FROM `+linkedAccounts+` k WHERE k.route=$1`, c.Account).Scan(&principal, &before)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if err := assignArea(ctx, tx, rev, c.Account, principal, c); err != nil {
		return err
	}
	// A new name becomes an area without a timing rule, as for a topic.
	after := []string{c.Area}
	for _, r := range c.Repositories {
		after = append(after, r.Area)
	}
	for _, area := range after {
		if area == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE attention_settings SET areas=jsonb_set(areas,ARRAY[$1::text],'{"mode":"anytime"}') WHERE NOT areas ? $1`, area); err != nil {
			return err
		}
	}
	// Forget a name that only this account used, such as a corrected typo.
	for _, area := range before {
		if _, err := tx.Exec(ctx, `UPDATE attention_settings SET areas=areas-$2::text WHERE $1 AND areas->$2->>'mode'='anytime' AND NOT `+areaInUse, area != "", area); err != nil {
			return err
		}
	}
	return nil
}
