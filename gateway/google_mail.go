package gateway

import (
	"cmp"
	"context"
	"encoding/base64"
	"mime"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// The one-time welcome review is deliberately narrower than an interactive search.
func (g googleReader) welcomeInbox(ctx context.Context, now time.Time) (string, error) {
	var list struct {
		Messages []gmailRef `json:"messages"`
	}
	params := url.Values{"labelIds": {"INBOX"}, "maxResults": {"10"}, "q": {"after:" + strconv.FormatInt(now.Add(-48*time.Hour).Unix(), 10)}, "fields": {"messages(id)"}}
	if err := g.get(ctx, "messages", params, &list); err != nil {
		return "", err
	}
	if len(list.Messages) > 10 {
		return "", errDenied
	}
	rows := make([]turn.GmailItem, len(list.Messages))
	group, sub := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, m := range list.Messages {
		group.Go(func() error { item, err := g.metadata(sub, m.ID); rows[i] = item; return err })
	}
	if err := group.Wait(); err != nil {
		return "", err
	}
	headers := []map[string]string{}
	for _, r := range rows {
		if r.ID != "" {
			headers = append(headers, map[string]string{"from": r.From, "subject": r.Subject})
		}
	}
	return encode(map[string]any{"messages": headers})
}

type mailPart struct {
	Type     string `json:"mimeType"`
	Filename string `json:"filename"`
	Headers  []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"headers"`
	Body struct {
		Data       string `json:"data"`
		Attachment string `json:"attachmentId"`
	} `json:"body"`
	Parts []mailPart `json:"parts"`
}

func (p mailPart) text() string { return p.typed("text/plain", 0) }

func (p mailPart) typed(kind string, depth int) string {
	if depth > 12 || p.Filename != "" || p.Body.Attachment != "" {
		return ""
	}
	if p.Type == kind {
		b, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(p.Body.Data, "="))
		return strings.ToValidUTF8(string(b), "")
	}
	for _, part := range p.Parts {
		if s := part.typed(kind, depth+1); s != "" {
			return s
		}
	}
	return ""
}

type apiMail struct {
	Labels  []string `json:"labelIds"`
	ID      string   `json:"id"`
	Thread  string   `json:"threadId"`
	Snippet string   `json:"snippet"`
	Payload mailPart `json:"payload"`
}

func (m apiMail) envelope(keepCodes bool) map[string]string {
	out := map[string]string{"messageId": m.ID, "threadId": m.Thread}
	for _, h := range m.Payload.Headers {
		switch k := strings.ToLower(h.Name); k {
		case "from", "to", "subject", "date", "message-id":
			out[k] = gmailText(h.Value)
		}
	}
	if subject, ok := out["subject"]; ok {
		out["subject"], _ = redactMail(subject, "", keepCodes)
	}
	return out
}

// The body needs the original subject. The envelope no longer has the code.
func (m apiMail) subject() string {
	for _, h := range m.Payload.Headers {
		if strings.EqualFold(h.Name, "subject") {
			return gmailText(h.Value)
		}
	}
	return ""
}

// removes names, one per line, what a draft loses when one plain text to one
// address replaces it. Nothing brings that back.
func (m apiMail) removes(to string) string {
	var out []string
	for _, h := range m.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "to", "cc", "bcc", "reply-to":
			list, err := addressList.ParseList(h.Value)
			if err != nil && h.Value != "" {
				out = append(out, h.Name+" "+h.Value)
			}
			for _, a := range list {
				if !strings.EqualFold(a.Address, to) {
					out = append(out, h.Name+" "+a.Address)
				}
			}
		case "in-reply-to":
			out = append(out, "Its place in the conversation")
		}
	}
	out = append(out, m.Payload.extras()...)
	for i := range out {
		// A name with a line break must not pass for a line of its own.
		out[i] = strings.Join(strings.Fields(out[i]), " ")
	}
	return strings.Join(out, "\n")
}

// extras are the files and the formatting of a mail.
func (p mailPart) extras() (out []string) {
	switch {
	case p.Type == "text/html" && p.Filename == "":
		return []string{"Any formatting and links"}
	case p.Filename != "" || len(p.Parts) == 0 && p.Type != "text/plain" && !strings.HasPrefix(p.Type, "multipart/"):
		return []string{"File " + cmp.Or(p.Filename, "without a name")}
	}
	for _, part := range p.Parts {
		out = append(out, part.extras()...)
	}
	return out
}

func (m apiMail) result(keepCodes bool) map[string]string {
	out := m.envelope(keepCodes)
	text := m.Payload.text()
	if text == "" {
		text = m.Snippet
		out["format"] = "snippet"
	}
	// Leave room past the limit so a code at the cut keeps its context.
	if len(text) > 12000 {
		text = strings.ToValidUTF8(text[:12000], "")
	}
	_, text = redactMail(m.subject(), text, keepCodes)
	if len(text) > 10000 {
		text = strings.ToValidUTF8(text[:10000], "")
		out["truncated"] = "true"
	}
	out["text"] = text
	return out
}

// blank are the characters that show nothing or a gap. U+2800 is an empty
// Braille cell, which Unicode counts as a symbol.
func blank(r rune) bool {
	return r == '\u2800' || unicode.In(r, unicode.C, unicode.Z, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// mailAddress accepts nothing that a card could show as more than an address,
// such as a second line.
func mailAddress(raw string) bool {
	addr, err := mail.ParseAddress(raw)
	return err == nil && addr.Address == raw && !strings.ContainsFunc(raw, blank)
}

// mailSubject encodes text that a mail program would otherwise decode into
// something the owner did not see.
func mailSubject(s string) string {
	coded := mime.QEncoding.Encode("utf-8", s)
	if coded != s || !strings.Contains(s, "=?") {
		return coded
	}
	var words []string
	for part := range slices.Chunk([]byte(s), 45) {
		words = append(words, "=?utf-8?b?"+base64.StdEncoding.EncodeToString(part)+"?=")
	}
	return strings.Join(words, " ")
}
func ordinaryLabel(id string) bool {
	return strings.HasPrefix(id, "Label_") || id == "UNREAD" || id == "STARRED" || id == "INBOX"
}

func (g googleReader) mailTool(ctx context.Context, name string, a googleArgs) (string, error) {
	list := a.pagination("maxResults")
	if query := a.str("query"); query != "" {
		list.Set("q", query)
	}
	switch name {
	case "list_labels":
		return g.json(ctx, "GET", mailBase+"labels", nil, nil)
	case "list_filters":
		return g.json(ctx, "GET", mailBase+"settings/filters", nil, nil)
	case "search_threads":
		return g.searchThreads(ctx, list)
	case "list_drafts":
		return g.json(ctx, "GET", mailBase+"drafts", list, nil)
	case "get_thread":
		var thread struct {
			Messages []apiMail `json:"messages"`
		}
		if err := g.get(ctx, "threads/"+a.str("threadId"), url.Values{"format": {"full"}}, &thread); err != nil {
			return "", err
		}
		messages := []map[string]string{}
		for _, m := range thread.Messages {
			if !slices.Contains(m.Labels, "DRAFT") {
				messages = append(messages, m.result(g.codes == codesShow))
			}
		}
		return encode(map[string]any{"messages": messages})
	case "get_message", "get_draft":
		var m apiMail
		if name == "get_draft" {
			var draft struct {
				Message apiMail `json:"message"`
			}
			if err := g.get(ctx, "drafts/"+a.str("draftId"), url.Values{"format": {"full"}}, &draft); err != nil {
				return "", err
			}
			m = draft.Message
		} else if err := g.get(ctx, "messages/"+a.str("messageId"), url.Values{"format": {"full"}}, &m); err != nil {
			return "", err
		}
		if name == "get_message" && slices.Contains(m.Labels, "DRAFT") {
			return "", errDenied
		}
		return encode(m.result(g.codes == codesShow))
	case "send_message", "reply", "create_draft", "update_draft":
		if !mailAddress(a.str("to")) || strings.ContainsAny(a.str("subject"), "\r\n") {
			return "", errDenied
		}
		headers := "To: " + a.str("to") + "\r\nSubject: " + mailSubject(a.str("subject")) + "\r\n"
		message := map[string]string{}
		if name == "reply" {
			var m apiMail
			if err := g.get(ctx, "messages/"+a.str("messageId"), url.Values{"format": {"metadata"}, "metadataHeaders": {"Message-ID"}}, &m); err != nil {
				return "", err
			}
			ref := m.result(false)["message-id"]
			if m.Thread != a.str("threadId") || !strings.HasPrefix(ref, "<") || !strings.HasSuffix(ref, ">") || strings.ContainsAny(ref, "\r\n ") {
				return "", errDenied
			}
			headers += "In-Reply-To: " + ref + "\r\nReferences: " + ref + "\r\n"
			message["threadId"] = m.Thread
		}
		msg := headers + "MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(a.str("body")))
		message["raw"] = base64.RawURLEncoding.EncodeToString([]byte(msg))
		if name == "create_draft" || name == "update_draft" {
			method, path := "POST", "drafts"
			if name == "update_draft" {
				method, path = "PUT", "drafts/"+a.str("draftId")
			}
			return g.json(ctx, method, mailBase+path, url.Values{"fields": {"id,message(id,threadId)"}}, map[string]any{"message": message})
		}
		return g.json(ctx, "POST", mailBase+"messages/send", nil, message)
	case "create_label", "update_label":
		method, path := "POST", "labels"
		if name == "update_label" {
			method, path = "PATCH", "labels/"+a.str("labelId")
		}
		return g.json(ctx, method, mailBase+path, nil, map[string]string{"name": a.str("displayName")})
	case "update_message_labels":
		change := map[string]any{}
		for _, field := range []string{"addLabelIds", "removeLabelIds"} {
			if labels, ok := a[field].([]any); ok {
				for _, v := range labels {
					if !ordinaryLabel(v.(string)) {
						return "", errDenied
					}
				}
				change[field] = labels
			}
		}
		if len(change) == 0 {
			return "", errGoogleArguments
		}
		return g.json(ctx, "POST", mailBase+"messages/"+a.str("messageId")+"/modify", url.Values{"fields": {"id"}}, change)
	case "create_filter":
		if !strings.HasPrefix(a.str("labelId"), "Label_") {
			return "", errDenied
		}
		return g.json(ctx, "POST", mailBase+"settings/filters", nil, map[string]any{"criteria": map[string]string{"query": a.str("query")}, "action": map[string]any{"addLabelIds": []string{a.str("labelId")}}})
	}
	unit := "message"
	if strings.Contains(name, "_thread") {
		unit = "thread"
	}
	endpoint := mailBase + unit + "s/" + a.str(unit+"Id") + "/"
	op, _, _ := strings.Cut(name, "_")
	if op == "trash" || op == "untrash" {
		return g.json(ctx, "POST", endpoint+op, url.Values{"fields": {"id"}}, nil)
	}
	labels, _ := a["labelIds"].([]any)
	for _, label := range labels {
		if !ordinaryLabel(label.(string)) {
			return "", errDenied
		}
	}
	field := "addLabelIds"
	if op == "unlabel" || op == "unmark" {
		field = "removeLabelIds"
	}
	if op == "mark" || op == "unmark" {
		labels = []any{"SPAM"}
	}
	if len(labels) == 0 {
		return "", errDenied
	}
	return g.json(ctx, "POST", endpoint+"modify", url.Values{"fields": {"id"}}, map[string]any{field: labels})
}

// Gmail's thread listing includes snippets by default. Request IDs only, then
// fetch the latest non-draft envelope without acquiring any message bodies.
func (g googleReader) searchThreads(ctx context.Context, list url.Values) (string, error) {
	list.Set("fields", "threads(id),nextPageToken")
	var page struct {
		Threads []gmailRef `json:"threads"`
		Next    string     `json:"nextPageToken"`
	}
	if err := g.get(ctx, "threads", list, &page); err != nil {
		return "", err
	}
	if len(page.Threads) > 10 {
		return "", errDenied
	}
	rows := make([]map[string]string, len(page.Threads))
	group, sub := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, t := range page.Threads {
		group.Go(func() error {
			if !gmailMessageID.MatchString(t.ID) {
				return errDenied
			}
			var thread struct {
				Messages []apiMail `json:"messages"`
			}
			if err := g.get(sub, "threads/"+t.ID, url.Values{"format": {"metadata"}, "metadataHeaders": {"From", "Subject", "Date"}, "fields": {"messages(id,threadId,labelIds,payload(headers))"}}, &thread); err != nil {
				return err
			}
			for _, m := range slices.Backward(thread.Messages) {
				if !slices.Contains(m.Labels, "DRAFT") && m.Thread == t.ID {
					row := m.envelope(g.codes == codesShow)
					rows[i] = row
					break
				}
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return "", err
	}
	return encode(map[string]any{"threads": slices.DeleteFunc(rows, func(x map[string]string) bool { return x == nil }), "nextPageToken": page.Next})
}

func mailApproval(tool string, read bool, card *connector.ApprovalCard, values connector.ApprovalFields) {
	switch tool {
	case "send_message", "reply", "create_draft", "update_draft":
		if tool == "send_message" || tool == "reply" {
			card.Confirm = "Send email"
			card.Reject = "Don’t send"
			card.Effect = "This sends the email immediately."
			if tool == "reply" {
				card.Confirm = "Send reply"
			}
		} else {
			card.Confirm = "Save draft"
			card.Effect = "The draft stays unsent."
		}
		card.Title = card.Confirm
		values.Show(card, "To", "to")
		values.Show(card, "Subject", "subject")
		values.Show(card, "Message", "body")
	}
	if strings.HasPrefix(tool, "trash_") || strings.HasPrefix(tool, "mark_spam_") {
		card.Destructive = true
	}
}
