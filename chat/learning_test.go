package chat

import (
	"context"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestBackgroundAdmission(t *testing.T) {
	if refused(context.DeadlineExceeded) || refused(turn.ErrFailed) || !refused(turn.ErrOverloaded) || !refused(turn.ErrBusy) {
		t.Fatal("ambiguous retry")
	}
	job := &Job{topic: "owner", check: &assistantCheck{Routes: map[string]string{"work": "rev"}}}
	catalog := `[{"account":"other","read":["get_calendar"]}]`
	s := &Store{Gateway: textGateway(func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if !scope.Scheduled || scope.Routes["work"] != "rev" || q.Action != "list_mcp_tools" {
			t.Fatal("authorization scope")
		}
		return catalog, nil
	})}
	if s.checkJobAccess(t.Context(), job) != errMissingRead {
		t.Fatal("substituted account")
	}
	catalog = `[{"account":"work","read":["list_events"]}]`
	if err := s.checkJobAccess(t.Context(), job); err != nil {
		t.Fatal(err)
	}
}
