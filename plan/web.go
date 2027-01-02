package plan

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"waddleby.local/waddleby/setup"
)

// WebLogin is called serially by the agent's dedicated settings subscription.
// Only the authorization link and status cross back to the web service.
func WebLogin(dir string, models *Models) func(context.Context, string) string {
	var pending pendingLogin
	return func(ctx context.Context, request string) string {
		action, value, _ := strings.Cut(request, " ")
		if action == "models" {
			offers, err := Offers(ctx, dir, models.Profiles())
			if err != nil {
				return "unavailable"
			}
			data, _ := json.Marshal(offers)
			return string(data)
		}
		switch action {
		case "setup":
			groups, err := models.Groups(ctx)
			if err != nil {
				return "unavailable"
			}
			return setup.Encode(groups)
		case "change-setup":
			in, err := setup.Decode[setup.Change](value)
			if err != nil {
				return "unavailable"
			}
			return setup.Encode(models.Change(ctx, in))
		}
		status := "unavailable"
		err := withAccount(ctx, dir, true, func(a *connection, path string) error {
			switch action {
			case "status":
				status = "disconnected"
				if a.Subject != "" && a.ClientID != "" && a.authorize(ctx, path) == nil {
					status = "connected"
				}
			case "start":
				u, err := url.Parse(value)
				if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != "/auth/callback" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
					return nil
				}
				pending, status = a.beginLogin(value)
			case "finish":
				args, err := url.ParseQuery(value)
				if err != nil || pending.state == "" || args.Get("state") != pending.state || time.Now().After(pending.expires) {
					return nil
				}
				attempt := pending
				pending = pendingLogin{}
				if err = attempt.finish(ctx, a, path, args); err != nil {
					return err
				}
				status = "connected"
			}
			return nil
		})
		if err != nil {
			return "unavailable"
		}
		return status
	}
}
