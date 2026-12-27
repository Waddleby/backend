package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// Persistence is the complete worker interface available to the gateway.
// It deliberately has no general query, chat history or owner mutation.
type Persistence interface {
	Store
	reviewJournal
	meetQueue
	changeQueue
	leadQueue
	codeSetting
	codingQueue
	ReplacePeople(context.Context, []integration.PersonAlias) error
	ContinueReviews(context.Context, string, string, []integration.ToolApproval) (bool, error)
}

type transport interface {
	Call(context.Context, bus.Lane, string, []byte) ([]byte, error)
}

type Worker struct{ Bus transport }
type hook struct {
	Account                connector.Account
	Delivery, Kind, Entity string
	Origin                 connector.Origin
	At                     time.Time
}
type reviewTransition struct {
	From    string
	Records []integration.ReviewRecord
}
type continuation struct {
	Topic, Origin string
	Items         []integration.ToolApproval
}
type meeting struct {
	Account    turn.ToolAccount
	Code       string
	Start, End time.Time
}

// PollStatus omits its principal on the public wire. The gateway must still
// match it against the current grant before showing any status.
type pollStatus struct {
	Principal string
	Status    integration.PollStatus
}

func rpc[T any](ctx context.Context, b transport, lane bus.Lane, op string, input any, timeout time.Duration) (T, error) {
	var out T
	data, err := json.Marshal(input)
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, err := b.Call(ctx, lane, op, data)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(reply, &out, json.RejectUnknownMembers(true))
	return out, err
}
func request[T any](ctx context.Context, w Worker, op string, input any) (T, error) {
	v, err := rpc[T](ctx, w.Bus, bus.State, op, input, 10*time.Second)
	if errors.Is(err, integration.ErrConflict) {
		return v, settings.ErrConflict
	}
	return v, err
}
func (w Worker) update(ctx context.Context, op string, input any) error {
	_, err := request[struct{}](ctx, w, op, input)
	return err
}
func (w Worker) Exchange(ctx context.Context, call connector.Call) (connector.Result, error) {
	if call.Account.ID == home.ID {
		return request[connector.Result](ctx, w, "home", call)
	}
	return request[connector.Result](ctx, w, "discord", call)
}
func (w Worker) Webhook(ctx context.Context, a connector.Account, delivery, kind, entity string, origin connector.Origin, at time.Time) error {
	return w.update(ctx, "hook", hook{a, delivery, kind, entity, origin, at})
}

type requestLead struct {
	Account string
	Lead    turn.RequestLead
}

func (w Worker) NoteRequest(ctx context.Context, account string, lead turn.RequestLead) error {
	return w.update(ctx, "asked", requestLead{account, lead})
}
func (w Worker) LoginCodes(ctx context.Context) (string, error) {
	return request[string](ctx, w, "codes", nil)
}
func (w Worker) WithdrawReports(ctx context.Context, id string) error {
	return w.update(ctx, "withdraw", id)
}
func (w Worker) PollStatuses(ctx context.Context) (map[string]integration.PollStatus, error) {
	items, err := request[map[string]pollStatus](ctx, w, "polls", nil)
	if err != nil {
		return nil, err
	}
	result := make(map[string]integration.PollStatus, len(items))
	for id, v := range items {
		v.Status.Principal = v.Principal
		result[id] = v.Status
	}
	return result, nil
}
func (w Worker) AccountSuggestions(ctx context.Context) (map[string]integration.AccountHints, error) {
	return request[map[string]integration.AccountHints](ctx, w, "hints", nil)
}
func (w Worker) ReplacePeople(ctx context.Context, items []integration.PersonAlias) error {
	return w.update(ctx, "people", items)
}
func (w Worker) ContinueReviews(ctx context.Context, topic, origin string, items []integration.ToolApproval) (bool, error) {
	return request[bool](ctx, w, "continue", continuation{topic, origin, items})
}
func (w Worker) RecordReviews(ctx context.Context, from string, items []integration.ReviewRecord) error {
	return w.update(ctx, "record", reviewTransition{from, items})
}
func (w Worker) ClearReviews(ctx context.Context) error { return w.update(ctx, "clear", nil) }
func (w Worker) LoadReviews(ctx context.Context) ([]integration.ReviewRecord, error) {
	return request[[]integration.ReviewRecord](ctx, w, "restore", nil)
}
func (w Worker) MeetSpaces(ctx context.Context, a turn.ToolAccount) ([]string, error) {
	return request[[]string](ctx, w, "spaces", a)
}
func (w Worker) MeetReady(ctx context.Context, a turn.ToolAccount, code string, start, end time.Time) error {
	return w.update(ctx, "meeting", meeting{a, code, start, end})
}
func (w Worker) Coding(ctx context.Context, r connector.CodingReport) error {
	return w.update(ctx, "coding", r)
}
func (w Worker) SourceChanged(ctx context.Context, route, principal string) error {
	return w.update(ctx, "changed", sourceChange{route, principal})
}

type sourceChange struct{ Route, Principal string }

func reply(value any, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func StateHandler(s Persistence) bus.Handler {
	return func(ctx context.Context, op string, data []byte) ([]byte, error) {
		decode := func(v any) bool { return json.Unmarshal(data, v, json.RejectUnknownMembers(true)) == nil }
		var err error
		switch op {
		case "polls":
			items, e := s.PollStatuses(ctx)
			result := make(map[string]pollStatus, len(items))
			for id, v := range items {
				result[id] = pollStatus{v.Principal, v}
			}
			return reply(result, e)
		case "hints":
			return reply(s.AccountSuggestions(ctx))
		case "codes":
			return reply(s.LoginCodes(ctx))
		case "restore":
			return reply(s.LoadReviews(ctx))
		case "clear":
			err = s.ClearReviews(ctx)
		case "record":
			var in reviewTransition
			if !decode(&in) || len(in.Records) == 0 || len(in.Records) > 64 {
				return nil, errDenied
			}
			err = s.RecordReviews(ctx, in.From, in.Records)
		case "continue":
			var in continuation
			if !decode(&in) {
				return nil, errDenied
			}
			return reply(s.ContinueReviews(ctx, in.Topic, in.Origin, in.Items))
		case "withdraw":
			var id string
			if !decode(&id) || id == "" {
				return nil, errDenied
			}
			err = s.WithdrawReports(ctx, id)
		case "people":
			var in []integration.PersonAlias
			if !decode(&in) {
				return nil, errDenied
			}
			err = s.ReplacePeople(ctx, in)
		case "hook":
			var in hook
			if !decode(&in) {
				return nil, errDenied
			}
			err = s.Webhook(ctx, in.Account, in.Delivery, in.Kind, in.Entity, in.Origin, in.At)
		case "discord":
			var in connector.Call
			if !decode(&in) || in.Event == nil && in.Gap == "" || len(in.Account.Operations) > 0 || in.Receipt != nil || in.Read != nil {
				return nil, errDenied
			}
			return reply(s.Exchange(ctx, in))
		case "home":
			var in connector.Call
			if !decode(&in) || in.Account.ID != home.ID || len(in.Account.Operations) > 0 || in.Receipt != nil || in.Read != nil || in.Resume ||
				slices.ContainsFunc(in.Account.Resources, func(r connector.Resource) bool { return r.Writable || len(r.Actions) > 0 }) {
				return nil, errDenied
			}
			return reply(s.Exchange(ctx, in))
		case "coding":
			var in connector.CodingReport
			if !decode(&in) || !in.Valid() {
				return nil, errDenied
			}
			err = s.Coding(ctx, in)
		case "spaces":
			var in turn.ToolAccount
			if !decode(&in) {
				return nil, errDenied
			}
			return reply(s.MeetSpaces(ctx, in))
		case "meeting":
			var in meeting
			if !decode(&in) {
				return nil, errDenied
			}
			err = s.MeetReady(ctx, in.Account, in.Code, in.Start, in.End)
		case "asked":
			var in requestLead
			if !decode(&in) {
				return nil, errDenied
			}
			err = s.NoteRequest(ctx, in.Account, in.Lead)
		case "changed":
			var in sourceChange
			if !decode(&in) {
				return nil, errDenied
			}
			err = s.SourceChanged(ctx, in.Route, in.Principal)
		default:
			return nil, errDenied
		}
		return reply(struct{}{}, err)
	}
}
