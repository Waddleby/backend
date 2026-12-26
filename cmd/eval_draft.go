package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/evals"
)

// evalDraftCmd writes a private case from one real reply or update. The text
// stays on this machine until the owner runs the case with --live.
func evalDraftCmd() *cobra.Command {
	var d evals.Draft
	var port int
	var token, dir, update string
	c := &cobra.Command{
		Use: "draft [message ID]", Short: "Turn a reply that went wrong, or an update, into a private evaluation case", Args: cobra.MaximumNArgs(1),
		Long: "Reads one reply from the owner API on this machine and writes a case with addresses, links and long numbers replaced.\n" +
			"Use --update with the text of a notification that was missed or not worth sending. Nothing is sent to a model.",
		RunE: func(c *cobra.Command, args []string) error {
			if (len(args) == 1) == (update != "") {
				return errors.New("give either a message ID or --update")
			}
			now := time.Now()
			if update != "" {
				if d.Decision == "" {
					return errors.New("give the --decision you wanted")
				}
				d.Input, d.Now = update, now.UTC().Format(time.RFC3339)
				d.ID = "update-" + now.UTC().Format("20060102-150405")
			} else {
				if !chat.ValidID(args[0]) || d.Decision != "" {
					return errors.New("give a message ID without --decision")
				}
				secret, err := os.ReadFile(token)
				if err != nil {
					return err
				}
				api := ownerAPI{base: fmt.Sprintf("http://127.0.0.1:%d/v1/chat", port), token: strings.TrimSpace(string(secret))}
				if err := api.reply(c.Context(), args[0], &d); err != nil {
					return err
				}
				d.ID = "reply-" + args[0][:8]
			}
			built, err := d.Build(c.Context())
			if err != nil {
				return err
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			path := filepath.Join(dir, d.ID+".json")
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			if _, err = f.Write(built.JSON); err == nil {
				err = f.Close()
			} else {
				_ = f.Close()
			}
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			_, err = fmt.Fprintf(out, "Wrote %s\nRead it before you run it live or share it.\n", path)
			if err == nil && len(built.Names) > 0 {
				_, err = fmt.Fprintf(out, "Possible names left: %s. Replace them with --replace.\n", strings.Join(built.Names, ", "))
			}
			if err == nil && built.Lenient {
				_, err = fmt.Fprintln(out, "The original reply would pass. Add a --contains or --exclude that tells them apart.")
			}
			return err
		},
	}
	f := c.Flags()
	f.StringVar(&update, "update", "", "Text of an update instead of a message ID")
	f.StringVar(&d.Decision, "decision", "", "Wanted outcome for --update (silent, background or notify)")
	f.StringVar(&d.Purpose, "purpose", "", "What the case checks")
	f.StringVar(&d.Reply, "reply", "", "The answer you wanted")
	f.StringArrayVar(&d.Contains, "contains", nil, "Text a good answer has, repeatable")
	f.StringArrayVar(&d.Exclude, "exclude", nil, "Text a good answer leaves out, repeatable")
	f.StringToStringVar(&d.Replace, "replace", nil, "Names to swap, such as Lena=Mira")
	f.StringVar(&dir, "out", filepath.Join("private", "evals"), "Directory for the case")
	f.IntVar(&port, "port", 8080, "Port of the owner API on this machine")
	f.StringVar(&token, "token-file", filepath.Join("private", "chat_token"), "Owner token file")
	return c
}

type ownerAPI struct{ base, token string }

func (a ownerAPI) get(ctx context.Context, path string) (chat.Page, error) {
	var page chat.Page
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	if err != nil {
		return page, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("X-Waddleby-Contract", "v1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return page, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return page, fmt.Errorf("owner API returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return page, err
	}
	return page, json.Unmarshal(data, &page)
}

func (a ownerAPI) reply(ctx context.Context, id string, d *evals.Draft) error {
	page, err := a.get(ctx, "/trace/"+id)
	if err != nil {
		return err
	}
	if page.Trace == nil || page.Trace.Input == "" || page.Trace.Output == "" {
		return errors.New("choose a reply to one of your messages")
	}
	d.Main = page.Trace.Topic == page.ChatID
	d.Input, d.Observed = page.Trace.Input, page.Trace.Output
	at := time.Now()
	if len(page.Trace.Attempts) > 0 {
		at = page.Trace.Attempts[0].Started
	}
	d.Now = at.UTC().Format(time.RFC3339)
	// Only a reply that looked something up has sources.
	if sources, err := a.get(ctx, "/sources/"+id); err == nil && sources.Evidence != nil {
		d.Context = sources.Evidence.Items
	}
	return nil
}
