package gateway

import (
	"strings"
	"testing"
)

func TestMailSecretsStayInGateway(t *testing.T) {
	for _, tc := range []struct{ name, subject, body, secret string }{
		{"code in subject", "482913 is your Example verification code", "", "482913"},
		{"code in body", "Your login code", "Hi Mia,\n\nuse 482913 to continue.", "482913"},
		{"phrase far above code", "Welcome back", "Here is your verification code:\n\n\n      482 913\n\nIt expires in 10 minutes.", "482 913"},
		{"prefixed", "Your code", "G-482913 is your verification code. Don't share it.", "482913"},
		{"grouped letters", "Example confirmation code: HJK-9LM", "Your sign-in code is HJK-9LM.", "HJK-9LM"},
		{"service name", "Your Example code is 4829", "", "4829"},
		{"service name last", "4829 is your Example code", "", "4829"},
		{"mixed letters", "Sign in", "Your one-time password: k7Qp2x", "k7Qp2x"},
		{"capitals only", "Sign in", "Your one-time code is QWHZTK", "QWHZTK"},
		{"shared phrase", "Confirm it's you", "Your code is 4829. It expires in 5 minutes.", "4829"},
		{"German", "Ihr Sicherheitscode lautet 482913", "", "482913"},
		{"French", "Connexion", "Votre code de vérification : 482913", "482913"},
		{"Italian", "Accesso", "Il codice di verifica è 482913", "482913"},
		{"split by zero-width space", "Login code", "4829\u200b13", "482913"},
		{"reset link", "Reset your password", "Open https://example.org/a/9f8e7d6c to continue.", "9f8e7d6c"},
		{"tracked reset link", "Hello", "You asked to reset your password.\n\nhttps://ct.example.net/ls/click?upn=9f8e7d6c", "9f8e7d6c"},
		{"obvious link", "Hello", "https://example.org/password/9f8e7d6c", "9f8e7d6c"},
		{"magic link", "Hello", "Click the button to sign in to Example:\nhttps://example.org/a/9f8e7d6c", "9f8e7d6c"},
		{"German link", "Hallo", "Passwort zurücksetzen: https://example.org/a/9f8e7d6c", "9f8e7d6c"},
	} {
		subject, body := redactMail(tc.subject, tc.body, false)
		if out := subject + "\n" + body; strings.Contains(out, tc.secret) || !strings.Contains(out, "removed]") {
			t.Errorf("%s: %q", tc.name, out)
		}
	}
	// Trips, invoices and tracking depend on these numbers and links.
	for _, tc := range [][2]string{
		{"Your booking confirmation code is XKJ4P2", "Check in online at https://air.example.org/checkin?ref=XKJ4P2 from 12 May 2027."},
		{"Hotel confirmed", "Confirmation code: 48213375. Arrival after 15:00. Door code 4821."},
		{"Invoice 20391 is due", "Pay CHF 1250.00 by 31.12.2026. https://shop.example.org/invoices/20391"},
		{"Your pickup code is 7731", "Your discount code is 20272."},
		{"Parcel ready", "Your parcel 991234567890 is ready."},
		{"Security review on Friday", "Slides: https://docs.example.org/d/8812 for the 14:00 meeting."},
	} {
		if subject, body := redactMail(tc[0], tc[1], false); subject != tc[0] || body != tc[1] {
			t.Errorf("changed ordinary mail: %q %q", subject, body)
		}
	}
}

func TestOwnerKeepsCodesButNotLinks(t *testing.T) {
	subject, body := redactMail("Your login code is 482913", "Use 482913 or open https://example.org/a/9f8e7d6c", true)
	if subject != "Your login code is 482913" || body != "Use 482913 or open [link removed]" {
		t.Fatal(subject, body)
	}
}
