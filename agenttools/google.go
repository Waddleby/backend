package agenttools

import (
	"net/mail"
	"strings"
	"time"
)

func Mailbox(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s && !strings.ContainsAny(s, "\r\n,;<>") && len(s) <= 160
}

func (p Proposal) googleAction() bool {
	if p.Title == "" || strings.ContainsAny(p.Title, "\r\n") {
		return false
	}
	switch p.Operation {
	case "create_email":
		return Mailbox(p.Destination)
	case "create_event":
		left, right, ok := strings.Cut(p.Detail, " / ")
		a, e := time.Parse(time.RFC3339, left)
		b, f := time.Parse(time.RFC3339, right)
		return ok && p.Destination == "primary" && e == nil && f == nil && b.After(a)
	}
	return false
}
