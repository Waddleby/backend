package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"

	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

const gmailBatch = 10

var (
	gmailHistoryID = regexp.MustCompile("^[0-9]{1,32}$")
	gmailMessageID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,100}$")
	// Programs mark their mail so that nobody answers it. A person's has no such mark.
	bulkMail        = regexp.MustCompile(`(?i)^\s*(?:bulk|list|junk)\b`)
	machineSender   = regexp.MustCompile(`(?i)^(?:(?:no|do-?not)[-_.]?reply|notifications?|mailer-daemon)[-+_.@]`)
	errGmailMissing = errors.New("missing Gmail resource")
)

type googleReader struct {
	ifMatch string
	token   string
	// The owner's choice for login codes in mail.
	codes   string
	current func() bool
}

func (g googleReader) get(ctx context.Context, path string, params url.Values, out any) error {
	return g.read(ctx, mailBase+path, params, out)
}
func (g googleReader) read(ctx context.Context, endpoint string, params url.Values, out any) error {
	data, err := g.request(ctx, "GET", endpoint, params, nil)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, out) != nil {
		return mcpclient.ErrUnavailable
	}
	return nil
}

type gmailRef struct {
	ID string `json:"id"`
}

func (g googleReader) profile(ctx context.Context) (string, error) {
	var profile struct {
		History string `json:"historyId"`
	}
	err := g.get(ctx, "profile", url.Values{"fields": {"historyId"}}, &profile)
	if err != nil {
		return "", err
	}
	if !gmailHistoryID.MatchString(profile.History) {
		return "", mcpclient.ErrUnavailable
	}
	return profile.History, nil
}

func (g googleReader) page(ctx context.Context, in turn.GmailRequest) (turn.GmailPage, error) {
	var out turn.GmailPage
	cur := in.Cursor
	if len(cur.PageToken) > 2048 || cur.Offset < 0 || cur.HistoryID != "" && !gmailHistoryID.MatchString(cur.HistoryID) || cur.HistoryID == "" && (cur.More() || cur.Recovery) || cur.Recovery && in.Since.IsZero() {
		return out, errDenied
	}
	var ids []gmailRef
	var next, high string
	// Only the last page may promote the mailbox high-water mark. Until then
	// Google requires the original startHistoryId on every continuation.
	if cur.HistoryID != "" && !cur.Recovery {
		var changes struct {
			Records []struct {
				Added []struct {
					Message gmailRef `json:"message"`
				} `json:"messagesAdded"`
			} `json:"history"`
			History string `json:"historyId"`
			Next    string `json:"nextPageToken"`
		}
		params := url.Values{"startHistoryId": {cur.HistoryID}, "historyTypes": {"messageAdded"}, "labelId": {"INBOX"}, "maxResults": {strconv.Itoa(gmailBatch)}, "fields": {"history(messagesAdded(message(id))),historyId,nextPageToken"}}
		if cur.PageToken != "" {
			params.Set("pageToken", cur.PageToken)
		}
		err := g.get(ctx, "history", params, &changes)
		switch {
		case errors.Is(err, errGmailMissing):
			if in.Since.IsZero() {
				return out, mcpclient.ErrUnavailable
			}
			cur = turn.GmailCursor{}
		case err != nil:
			return out, err
		default:
			high, next = changes.History, changes.Next
			if !gmailHistoryID.MatchString(high) {
				return out, mcpclient.ErrUnavailable
			}
			for _, record := range changes.Records {
				for _, add := range record.Added {
					ids = append(ids, add.Message)
				}
			}
		}
	}
	if cur.HistoryID == "" {
		// Capture before listing so arrivals during recovery are found again by
		// the next history read. The first opt-in starts silently at this point.
		id, err := g.profile(ctx)
		if err != nil {
			return out, err
		}
		cur.HistoryID = id
		if in.Since.IsZero() {
			out.Cursor = cur
			return out, nil
		}
		cur.Recovery = true
	}
	if cur.Recovery {
		var list struct {
			Messages []gmailRef `json:"messages"`
			Next     string     `json:"nextPageToken"`
		}
		params := url.Values{"labelIds": {"INBOX"}, "maxResults": {strconv.Itoa(gmailBatch)}, "fields": {"messages(id),nextPageToken"}, "q": {"after:" + strconv.FormatInt(in.Since.Add(-2*time.Minute).Unix(), 10)}}
		if cur.PageToken != "" {
			params.Set("pageToken", cur.PageToken)
		}
		if err := g.get(ctx, "messages", params, &list); err != nil {
			return out, err
		}
		ids, next, high = list.Messages, list.Next, cur.HistoryID
	}
	if cur.Offset > len(ids) || len(next) > 2048 || next != "" && next == cur.PageToken {
		return out, mcpclient.ErrUnavailable
	}
	end := min(cur.Offset+gmailBatch, len(ids))
	batch := ids[cur.Offset:end]
	if end < len(ids) {
		cur.Offset = end
		out.Cursor = cur
	} else if next != "" {
		cur.PageToken = next
		cur.Offset = 0
		out.Cursor = cur
	} else {
		out.Cursor.HistoryID = high
	}
	items := make([]turn.GmailItem, len(batch))
	var requests errgroup.Group
	requests.SetLimit(4)
	for i, ref := range batch {
		requests.Go(func() error {
			item, err := g.metadata(ctx, ref.ID)
			if err == nil {
				items[i] = item
			}
			return err
		})
	}
	if err := requests.Wait(); err != nil {
		return turn.GmailPage{}, err
	}
	for _, item := range items {
		if item.ID != "" {
			out.Messages = append(out.Messages, item)
		}
	}
	return out, nil
}

func (g googleReader) metadata(ctx context.Context, id string) (turn.GmailItem, error) {
	var item turn.GmailItem
	if !gmailMessageID.MatchString(id) {
		return item, mcpclient.ErrUnavailable
	}
	var row struct {
		ID      string   `json:"id"`
		Thread  string   `json:"threadId"`
		Labels  []string `json:"labelIds"`
		At      string   `json:"internalDate"`
		Snippet string   `json:"snippet"`
		Payload struct {
			Headers []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"headers"`
		} `json:"payload"`
	}
	params := url.Values{"format": {"metadata"}, "metadataHeaders": {"From", "Subject", "List-Id", "List-Unsubscribe", "Precedence", "Auto-Submitted"}, "fields": {"id,threadId,labelIds,payload(headers(name,value))"}}
	if g.codes == codesNotify {
		params.Set("fields", "id,threadId,labelIds,internalDate,snippet,payload(headers(name,value))")
	}
	err := g.get(ctx, "messages/"+id, params, &row)
	if errors.Is(err, errGmailMissing) {
		return item, nil
	}
	if err != nil {
		return item, err
	}
	if row.ID != id || !gmailMessageID.MatchString(row.Thread) {
		return item, mcpclient.ErrUnavailable
	}
	if !slices.Contains(row.Labels, "INBOX") || slices.Contains(row.Labels, "DRAFT") || slices.Contains(row.Labels, "SPAM") || slices.Contains(row.Labels, "TRASH") {
		return item, nil
	}
	item.ID, item.Thread = id, row.Thread
	subject, list := "", false
	for _, h := range row.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "from":
			if addr, e := mail.ParseAddress(h.Value); e == nil {
				item.From = gmailText(addr.Address)
			} else {
				item.From = gmailText(h.Value)
			}
		case "subject":
			subject = gmailText(h.Value)
			item.Subject, _ = redactMail(subject, "", g.codes == codesShow)
		case "list-id":
			list, item.Automated = true, true
		case "list-unsubscribe":
			item.Automated = true
		case "precedence":
			item.Automated = item.Automated || bulkMail.MatchString(h.Value)
		case "auto-submitted":
			item.Automated = item.Automated || !strings.EqualFold(strings.TrimSpace(h.Value), "no")
		}
	}
	item.Automated = item.Automated || machineSender.MatchString(item.From)
	if g.codes == codesNotify && !list {
		item.Code = g.freshCode(ctx, id, subject, row.Snippet, row.At)
	}
	if item.Subject == "" {
		item.Subject = "(no subject)"
	}
	return item, nil
}
func gmailText(v string) string {
	s := strings.Join(strings.FieldsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }), " ")
	if len(s) > 320 {
		s = strings.ToValidUTF8(s[:320], "")
	}
	return s
}
