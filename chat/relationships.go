package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type PersonAlias struct{ Connector, Principal, Reference, Person, Label, Organization, Guest string }

// Rebuild only the projection, leaving source reports and explicit corrections
// intact. The clock invalidates connected clients' existing person views.
func (s *Store) ReplacePeople(ctx context.Context, aliases []PersonAlias) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var changed bool
		if err := tx.QueryRow(ctx, `WITH incoming AS (
   SELECT * FROM jsonb_to_recordset($1::jsonb) AS x("Connector" text,"Principal" text,"Reference" text,"Person" text,"Label" text,"Organization" text,"Guest" text))
   SELECT EXISTS((SELECT * FROM incoming EXCEPT SELECT * FROM people_projection)
   UNION ALL (SELECT * FROM people_projection EXCEPT SELECT * FROM incoming))`, aliases).Scan(&changed); err != nil || !changed {
			return false, err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM people_projection"); err != nil {
			return false, err
		}
		for _, a := range aliases {
			if _, err := tx.Exec(ctx, "INSERT INTO people_projection VALUES($1,$2,$3,$4,$5,$6,$7)", a.Connector, a.Principal, a.Reference, a.Person, a.Label, a.Organization, a.Guest); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}
