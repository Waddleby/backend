package gateway

import (
	"context"
	"errors"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

const (
	// senderAge is how long before a mail an earlier one from its sender must
	// have arrived. One night would only stop a sender in a hurry. A week also
	// gives the owner time to notice and mute a stranger who writes ahead.
	senderAge = 7 * 24 * time.Hour
	// How many matches of a search are read to confirm one.
	senderMatches = 10
)

type mailHead struct {
	labels  []string
	at      time.Time
	headers []mailHeader
}

func (m mailHead) values(name string) (out []string) {
	for _, h := range m.headers {
		if strings.EqualFold(h.Name, name) {
			out = append(out, h.Value)
		}
	}
	return out
}

func (m mailHead) discarded() bool {
	return slices.ContainsFunc(m.labels, func(s string) bool { return s == "SPAM" || s == "TRASH" || s == "DRAFT" })
}

// automatic is an answer that a program sent in the owner's name, such as an
// absence note. A stranger can cause one.
func (m mailHead) automatic() bool {
	if len(m.values("X-Autoreply")) > 0 || len(m.values("Precedence")) > 0 {
		return true
	}
	return slices.ContainsFunc(m.values("Auto-Submitted"), func(s string) bool { return !strings.EqualFold(strings.TrimSpace(s), "no") })
}

// head reads the named headers of one message, never its text.
func (g googleReader) head(ctx context.Context, id string, names ...string) (mailHead, error) {
	var out mailHead
	if !gmailMessageID.MatchString(id) {
		return out, errDenied
	}
	var row struct {
		ID      string   `json:"id"`
		Labels  []string `json:"labelIds"`
		At      string   `json:"internalDate"`
		Payload struct {
			Headers []mailHeader `json:"headers"`
		} `json:"payload"`
	}
	if err := g.get(ctx, "messages/"+id, url.Values{"format": {"metadata"}, "metadataHeaders": names, "fields": {"id,labelIds,internalDate,payload(headers(name,value))"}}, &row); err != nil {
		return out, err
	}
	ms, err := strconv.ParseInt(row.At, 10, 64)
	if err != nil || row.ID != id {
		return out, mcpclient.ErrUnavailable
	}
	return mailHead{row.Labels, time.UnixMilli(ms), row.Payload.Headers}, nil
}

// anyMail reports whether one of the messages a search found is what it looked
// for. Gmail also matches names and parts of an address, so a hit alone proves
// nothing.
func (g googleReader) anyMail(ctx context.Context, label, query string, names []string, is func(mailHead) bool) (bool, error) {
	var list struct {
		Messages []gmailRef `json:"messages"`
	}
	params := url.Values{"maxResults": {strconv.Itoa(senderMatches)}, "fields": {"messages(id)"}, "q": {query}}
	if label != "" {
		params.Set("labelIds", label)
	}
	if err := g.get(ctx, "messages", params, &list); err != nil {
		return false, err
	}
	for _, ref := range list.Messages[:min(senderMatches, len(list.Messages))] {
		m, err := g.head(ctx, ref.ID, names...)
		if errors.Is(err, errGmailMissing) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !m.discarded() && is(m) {
			return true, nil
		}
	}
	return false, nil
}

// knownSender answers one question about one mail: did the owner write to its
// sender before, or did mail from the same address arrive at least a week
// earlier? Only the exact address counts, and Gmail must have confirmed it both
// times. An organization's domain is no proof, because strangers can also have
// an address at many of them. Nothing about the search is kept or returned.
func (g googleReader) knownSender(ctx context.Context, id string) (bool, error) {
	m, err := g.head(ctx, id, "From", "Subject", "Authentication-Results", "Return-Path", "List-Id", "Reply-To", "In-Reply-To", "References")
	if errors.Is(err, errGmailMissing) {
		return false, nil
	}
	if err != nil || m.discarded() {
		return false, err
	}
	address := m.sender()
	if address == "" || !m.ownWords(address) {
		return false, nil
	}
	written, err := g.anyMail(ctx, "SENT", "{to:"+address+" cc:"+address+" bcc:"+address+"} before:"+strconv.FormatInt(m.at.Unix(), 10),
		[]string{"To", "Cc", "Bcc", "Auto-Submitted", "Precedence", "X-Autoreply"}, func(sent mailHead) bool {
			return slices.Contains(sent.labels, "SENT") && sent.at.Before(m.at) && !sent.automatic() &&
				slices.ContainsFunc(slices.Concat(sent.values("To"), sent.values("Cc"), sent.values("Bcc")), func(v string) bool {
					list, err := mail.ParseAddressList(v)
					return err == nil && slices.ContainsFunc(list, func(a *mail.Address) bool { return strings.EqualFold(a.Address, address) })
				})
		})
	if err != nil || written {
		return written, err
	}
	limit := m.at.Add(-senderAge)
	return g.anyMail(ctx, "", "from:"+address+" before:"+strconv.FormatInt(limit.Unix(), 10),
		[]string{"From", "Authentication-Results", "Return-Path"}, func(old mailHead) bool { return !old.at.After(limit) && old.sender() == address })
}

func (g googleReader) checkSender(ctx context.Context, message string) (string, error) {
	known, err := g.knownSender(ctx, message)
	if err != nil {
		return "", err
	}
	return encode(turn.GmailSender{Known: known})
}
