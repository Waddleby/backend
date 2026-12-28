package chat

import "testing"

func TestSignInAlert(t *testing.T) {
	for subject, want := range map[string]string{
		"New sign-in to your account":       "a new sign-in",
		"Neue Anmeldung bei deinem Konto":   "a new sign-in",
		"Nouvelle connexion à votre compte": "a new sign-in",
		"Your password was changed":         "a password or recovery change",
		"Security alert":                    "a security alert",
		"Sicherheitswarnung":                "a security alert",

		"New login page mockups":                               "",
		"Re: New sign-in to your account":                      "",
		"[acme/web] Security alert: 3 vulnerable dependencies": "",
		"Your sign-in code":                                    "",
		"Reset your password":                                  "",
	} {
		sender, what := signInAlert("no-reply@example.org · " + subject)
		if what != want || (sender != "") != (want != "") {
			t.Errorf("%q: %q %q", subject, sender, what)
		}
	}
	// The sender is quoted in the question, so it must be a plain address.
	for _, from := range []string{"[bank](https://evil.example)", "Bank <a@example.org>", "a@b@example.org", "example.org"} {
		if _, what := signInAlert(from + " · New sign-in to your account"); what != "" {
			t.Errorf("quoted %q", from)
		}
	}
}
