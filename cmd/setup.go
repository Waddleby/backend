package cmd

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"strings"
	"sync"

	"waddleby.local/waddleby/api"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
	"waddleby.local/waddleby/telemetry"
)

// apiSetup holds the keys that only the API uses: for calls and for push.
type apiSetup struct {
	files   *setup.Files
	store   *chat.Store
	mu      sync.Mutex
	voice   api.VoiceProvider
	push    *push.Client
	changed chan struct{}
}

func openAPISetup(cfg apiConfig, store *chat.Store) (*apiSetup, error) {
	s := &apiSetup{store: store, changed: make(chan struct{})}
	s.files = &setup.Files{Dir: settings.Root + "/access", Changed: func() { _ = s.load() }, Forms: []setup.Form{
		{ID: "calls", Section: "models", Title: "Calls", Guide: "calls",
			Description: "For live calls with Pip. The provider hears the call and bills you for it. Another provider has to offer the same live sessions as OpenAI.",
			Fields: []connector.Field{
				{Key: "key", Type: "secret", Label: "API key", Required: true},
				{Key: "url", Type: "url", Label: "API address", Placeholder: api.OpenAIVoice, Hint: "Leave it empty for OpenAI.", Advanced: true},
				{Key: "model", Type: "text", Label: "Model", Placeholder: api.LiveModel, Advanced: true},
				{Key: "allowHTTP", Type: "toggle", Label: "Allow plain HTTP on a private network", Advanced: true},
			},
			Check: func(e settings.Entry) error { _, err := readVoice(e); return err },
			Try: func(ctx context.Context, e settings.Entry) (string, error) {
				v, err := readVoice(e)
				if err != nil {
					return "", err
				}
				return v.Check(ctx)
			}},
		{ID: "push", Section: "background", Title: "Notifications on iPhone and iPad", Guide: "apple-app",
			Description: "Only for an app that you signed with your own Apple developer account.",
			Fields: []connector.Field{
				{Key: "team", Type: "text", Label: "Team ID", Required: true}, {Key: "keyId", Type: "text", Label: "Key ID", Required: true},
				{Key: "key", Type: "file", Label: "Key file", Required: true, Hint: "The .p8 file for the Apple Push Notification service."},
				{Key: "topic", Type: "text", Label: "App’s bundle ID", Required: true, Placeholder: "com.example.waddleby"},
				{Key: "sandbox", Type: "toggle", Label: "App installed from Xcode", Advanced: true},
			},
			Check: func(e settings.Entry) error { _, err := readPush(e); return err }},
	}}
	if err := s.takeOver(cfg); err != nil {
		return nil, err
	}
	return s, s.load()
}

func readVoice(e settings.Entry) (api.VoiceProvider, error) {
	v := api.VoiceProvider{URL: strings.TrimRight(cmp.Or(setup.Text(e, "url"), api.OpenAIVoice), "/"), Key: setup.Text(e, "key"), Model: cmp.Or(setup.Text(e, "model"), api.LiveModel)}
	if strings.ContainsAny(v.Key, " \t") {
		return v, setup.Problem("The key contains a space.")
	}
	return v, nil
}

func readPush(e settings.Entry) (*push.Client, error) {
	sandbox, _ := e.Values["sandbox"].(bool)
	client, err := push.New(setup.Text(e, "team"), setup.Text(e, "keyId"), setup.Text(e, "topic"), setup.Text(e, "key"), sandbox)
	if err != nil {
		return nil, setup.Problem("Check the team ID, the key ID and the key file.")
	}
	return client, nil
}

func (s *apiSetup) takeOver(cfg apiConfig) error {
	if key := setup.Lookup("WADDLEBY_LIVE_VOICE_API_KEY"); key != "" {
		if err := s.files.Import("calls", []string{"WADDLEBY_LIVE_VOICE_API_KEY"}, setup.Imported("Calls", settings.Values{}, map[string]string{"key": key})); err != nil {
			return err
		}
	}
	if cfg.Topic == "" && cfg.KeyID == "" {
		return nil
	}
	key, err := cfg.Database.Connection.secret("apns_key")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return s.files.Import("push", []string{"WADDLEBY_APNS_TOPIC", "WADDLEBY_APNS_KEY_ID", "WADDLEBY_APNS_SANDBOX", "private/apns_key"},
		setup.Imported("Notifications on iPhone and iPad", settings.Values{"team": cmp.Or(cfg.OldTeam, cfg.Team), "keyId": cfg.KeyID, "topic": cfg.Topic, "sandbox": cfg.Sandbox}, map[string]string{"key": key}))
}

func (s *apiSetup) load() error {
	calls, err := s.files.Entries("calls")
	if err != nil {
		return err
	}
	alerts, err := s.files.Entries("push")
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.voice, s.push = api.VoiceProvider{}, nil
	if len(calls) > 0 {
		s.voice, _ = readVoice(calls[0])
	}
	if len(alerts) > 0 {
		s.push, _ = readPush(alerts[0])
	}
	on := s.push != nil
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	s.store.EnablePush(on)
	return nil
}

func (s *apiSetup) Voice() api.VoiceProvider {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.voice
}

// deliver sends alerts with the current key until ctx ends.
func (s *apiSetup) deliver(ctx context.Context, metrics *telemetry.Metrics) error {
	for ctx.Err() == nil {
		s.mu.Lock()
		client, changed := s.push, s.changed
		s.mu.Unlock()
		session, stop := context.WithCancel(ctx)
		go func() {
			select {
			case <-changed:
				stop()
			case <-session.Done():
			}
		}()
		var err error
		if client == nil {
			<-session.Done()
		} else {
			err = s.store.DeliverPush(session, func(ctx context.Context, alert push.Alert) push.Outcome {
				call := metrics.Begin("push")
				result := client.Send(ctx, alert)
				call.End(map[push.Outcome]string{push.Sent: "accepted", push.Unregistered: "unregistered", push.Retry: "retry", push.Rejected: "rejected"}[result])
				return result
			})
		}
		stop()
		if err != nil {
			return err
		}
	}
	return nil
}
