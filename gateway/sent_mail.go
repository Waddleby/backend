package gateway

import (
	"cmp"
	"context"
	"errors"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/turn"
)

const (
	sentWindow  = 14 * 24 * time.Hour
	sentThreads = 25
)

// Quoted text starts here in common mail programs.
var quotedMail = regexp.MustCompile(`(?m)^(?:>.*|-{2,} ?(?:Original|Ursprüngliche|Message d|Messaggio|Mensaje|Forwarded|Weitergeleitete).*|_{10,}|(?:On|Am|Le|Il|El) .{6,160}(?:wrote|schrieb|écrit|scritto|escribió).{0,80}:?|(?:From|Von|De|Da): .+)$`)

// A question, or a request in the languages Pip is used in.
var asksReply = regexp.MustCompile(`(?i)(?:\pL[^\n.!?]{0,400}\?(?:\s|$)|(?:^|[^\pL])(?:let me know|could you|can you|would you|please (?:confirm|send|reply|advise|share|check|let)|get back to me|(?:hear|hearing) (?:back )?from you|` +
	`gib(?:t)? (?:mir|uns) (?:kurz )?bescheid|geben sie (?:mir|uns) (?:kurz )?bescheid|kannst du|könntest du|können sie|könnten sie|bitte (?:um|sende|senden|schick|melde|bestätig)\pL*|freue mich (?:auf|über) (?:deine|ihre|eine)|` +
	`peux-tu|pourrais-tu|pouvez-vous|pourriez-vous|merci de (?:me|nous|bien|confirmer)|dans l['’]attente|` +
	`puoi|potresti|potrebbe|fammi sapere|mi faccia sapere|in attesa|` +
	`puedes|podrías|podría|avísame|quedo a la espera)(?:[^\pL]|$))`)

// Polite closings invite a question but expect none.
var courtesy = regexp.MustCompile(`(?i)[^.!?\n]*(?:(?:any|further|more|other) (?:questions|queries|concerns)|(?:if|should) you (?:need|have|want|would like) (?:any|more|anything|further|to)|feel free|don['’]t hesitate|do not hesitate|no (?:need|rush) to (?:reply|respond|answer)|no reply (?:needed|necessary)|how are you|hope (?:you|this|all)|` +
	`bei (?:fragen|rückfragen|unklarheiten)|falls (?:du|sie|ihr) (?:noch )?(?:fragen|etwas)|(?:zögere|zögern sie) nicht|wie geht(?:['’]s| es)|keine antwort nötig|` +
	`n['’]hésite[zs]? pas|si (?:tu as|vous avez) (?:des|d['’]autres) questions|comment (?:vas-tu|allez-vous)|` +
	`non esitare|non esiti|per qualsiasi domanda|come stai|` +
	`no dudes|no dude|cualquier (?:duda|pregunta)|cómo estás)[^.!?\n]*[.!?]?`)

// requestIn returns the owner's words around a request, or nothing. It looks
// only above quoted mail and signatures. A model judges the rest later.
func requestIn(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if at := quotedMail.FindStringIndex(body); at != nil {
		body = body[:at[0]]
	}
	// Signatures and links contain question marks too.
	if own, _, ok := strings.Cut(body, "\n-- \n"); ok {
		body = own
	}
	_, body = redactMail("", sentLink.ReplaceAllString(body, " "), false)
	body = courtesy.ReplaceAllString(body, " ")
	at := asksReply.FindStringIndex(body)
	if at == nil {
		return ""
	}
	// Some words before the question say what it is about.
	start := max(0, at[0]-160)
	for start > 0 && !utf8.RuneStart(body[start]) {
		start--
	}
	return clip(strings.Join(strings.Fields(body[start:]), " "), 480)
}

var sentLink = regexp.MustCompile(`https?://\S+`)

// answersMail skips recipients that never answer.
func answersMail(address string) bool {
	local, _, ok := strings.Cut(strings.ToLower(address), "@")
	if !ok {
		return false
	}
	flat := strings.NewReplacer("-", "", "_", "", ".", "").Replace(local)
	return !slices.ContainsFunc([]string{"noreply", "donotreply", "mailer", "unsubscribe", "notification", "bounce", "automat"}, func(s string) bool { return strings.Contains(flat, s) })
}

// unanswered lists threads whose latest message is a request the owner sent.
// Only the owner's words around the request leave the gateway.
func (g googleReader) unanswered(ctx context.Context, now time.Time) ([]turn.OpenRequest, error) {
	var list struct {
		Messages []struct {
			ID     string `json:"id"`
			Thread string `json:"threadId"`
		} `json:"messages"`
	}
	q := "after:" + strconv.FormatInt(now.Add(-sentWindow).Unix(), 10) + " before:" + strconv.FormatInt(now.Add(-48*time.Hour).Unix(), 10) + " -in:chats -in:trash"
	if err := g.get(ctx, "messages", url.Values{"labelIds": {"SENT"}, "maxResults": {"60"}, "q": {q}, "fields": {"messages(id,threadId)"}}, &list); err != nil {
		return nil, err
	}
	var threads []string
	for _, m := range list.Messages {
		if !gmailMessageID.MatchString(m.ID) || !gmailMessageID.MatchString(m.Thread) {
			return nil, errDenied
		}
		if !slices.Contains(threads, m.Thread) && len(threads) < sentThreads {
			threads = append(threads, m.Thread)
		}
	}
	found := make([]turn.OpenRequest, len(threads))
	var requests errgroup.Group
	requests.SetLimit(4)
	for i, id := range threads {
		requests.Go(func() error {
			item, err := g.unansweredThread(ctx, id, now)
			if err == nil {
				found[i] = item
			}
			return err
		})
	}
	if err := requests.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(found, func(m turn.OpenRequest) bool { return m.Thread == "" }), nil
}

func (g googleReader) unansweredThread(ctx context.Context, id string, now time.Time) (turn.OpenRequest, error) {
	var none turn.OpenRequest
	var thread struct {
		Messages []struct {
			apiMail
			At string `json:"internalDate"`
		} `json:"messages"`
	}
	err := g.get(ctx, "threads/"+id, url.Values{"format": {"metadata"}, "metadataHeaders": {"From", "To", "Cc", "Subject"}, "fields": {"messages(id,threadId,labelIds,internalDate,payload(headers(name,value)))"}}, &thread)
	if errors.Is(err, errGmailMissing) {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	rows := slices.DeleteFunc(thread.Messages, func(m struct {
		apiMail
		At string `json:"internalDate"`
	}) bool {
		return slices.Contains(m.Labels, "DRAFT") || slices.Contains(m.Labels, "TRASH") || slices.Contains(m.Labels, "SPAM")
	})
	if len(rows) == 0 {
		return none, nil
	}
	last := rows[len(rows)-1]
	ms, err := strconv.ParseInt(last.At, 10, 64)
	sent := time.UnixMilli(ms)
	if err != nil || !gmailMessageID.MatchString(last.ID) || !slices.Contains(last.Labels, "SENT") || slices.Contains(last.Labels, "INBOX") || sent.After(now.Add(-48*time.Hour)) || sent.Before(now.Add(-sentWindow)) {
		return none, nil // Answered, a note to self, or too recent.
	}
	var to []*mail.Address
	for _, h := range last.Payload.Headers {
		if strings.EqualFold(h.Name, "to") {
			to, _ = mail.ParseAddressList(h.Value)
		}
	}
	// A mail to many people rarely needs an answer from each of them.
	if len(to) == 0 || len(to) > 3 || !slices.ContainsFunc(to, func(a *mail.Address) bool { return answersMail(a.Address) }) {
		return none, nil
	}
	var full apiMail
	if err := g.get(ctx, "messages/"+last.ID, url.Values{"format": {"full"}, "fields": {"id,labelIds,payload(mimeType,filename,headers,body,parts)"}}, &full); err != nil {
		if errors.Is(err, errGmailMissing) {
			return none, nil
		}
		return none, err
	}
	words := requestIn(full.Payload.text())
	if full.ID != last.ID || words == "" {
		return none, nil
	}
	subject, _ := redactMail(last.subject(), "", false)
	names := make([]string, len(to))
	for i, a := range to {
		names[i] = cmp.Or(gmailText(a.Name), gmailText(a.Address))
	}
	return turn.OpenRequest{Thread: id, Message: last.ID, To: clip(strings.Join(names, ", "), 160), Subject: clip(cmp.Or(subject, "No subject"), 160), Words: words, Sent: sent.UTC()}, nil
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
