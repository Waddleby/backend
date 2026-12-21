package worker

import (
	"context"
	"testing"

	"waddleby.local/waddleby/chat"
)

type pending struct {
	owner, incident, routine, private *chat.Job
}

func (q pending) NextJob(_ context.Context, interactiveOnly bool) (*chat.Job, error) {
	if q.owner != nil || interactiveOnly {
		return q.owner, nil
	}
	if q.incident != nil {
		return q.incident, nil
	}
	return q.routine, nil
}
func (q pending) NextIncident(context.Context) (*chat.Job, error) { return q.incident, nil }
func (q pending) NextPrivate(context.Context) (*chat.Job, error)  { return q.private, nil }

func TestReservedCapacity(t *testing.T) {
	owner, incident, routine := new(chat.Job), new(chat.Job), new(chat.Job)
	for _, tc := range []struct {
		name                           string
		backgroundMax, used, incidents int
		queue                          pending
		want                           *chat.Job
	}{
		{"owner headroom", 2, 2, 1, pending{owner: owner, routine: routine}, owner},
		{"never spend owner slot", 2, 2, 1, pending{incident: incident}, nil},
		{"hold spare", 2, 1, 0, pending{routine: routine}, nil},
		{"use spare", 2, 1, 0, pending{routine: routine, incident: incident}, incident},
		{"incident already running", 2, 1, 1, pending{routine: routine}, routine},
		{"one background slot", 1, 0, 0, pending{routine: routine}, routine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := admission{backgroundMax: tc.backgroundMax}
			got, _, err := a.next(t.Context(), tc.queue, tc.used, tc.incidents)
			if err != nil || got != tc.want {
				t.Fatalf("admitted %p, want %p: %v", got, tc.want, err)
			}
		})
	}
}

func TestPrivateWorkFairness(t *testing.T) {
	a := admission{backgroundMax: 3}
	q := pending{routine: new(chat.Job), private: new(chat.Job)}
	expect := func(want *chat.Job) {
		t.Helper()
		got, _, err := a.next(t.Context(), q, 0, 0)
		if err != nil || got != want {
			t.Fatalf("admitted %p, want %p: %v", got, want, err)
		}
	}
	expect(q.routine)
	q.owner = new(chat.Job)
	expect(q.owner)
	q.owner = nil
	q.incident = new(chat.Job)
	expect(q.incident)
	q.incident = nil
	expect(q.private)
	expect(q.routine)
	expect(q.private)
}
