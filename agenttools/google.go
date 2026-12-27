package agenttools

import (
	"net/mail"
	"strings"
)

func Mailbox(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s && !strings.ContainsAny(s, "\r\n,;<>") && len(s) <= 160
}
