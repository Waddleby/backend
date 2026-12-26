package gateway

import (
	"regexp"
	"strings"
	"unicode"
)

// A login code or reset link is enough to take over an account. Remove both
// before mail leaves the gateway, so no prompt, event or saved snapshot has
// them. The owner can choose to keep codes, never links. This runs ahead of any model and must not depend on one. Prefer
// removing a harmless number over letting a code through, but leave booking
// references alone because trips depend on them.
const (
	codeRemoved = "[code removed]"
	linkRemoved = "[link removed]"
)

var (
	// Phrases that only describe a login code.
	codePhrase = regexp.MustCompile(`(?i)(?:verification|security|log-?in|sign-?in|authentication|authorization|two-factor|2fa|one[- ]?time|single-use|device)[ -](?:pass)?(?:codes?|passwords?|pins?)\b|\bpasscodes?\b|\botp\b` +
		`|(?:verifizierungs|sicherheits|anmelde|einmal|authentifizierungs|login)-?(?:codes?|passwort|kennwort|pin)\b` +
		`|code (?:de |d['’])(?:vérification|sécurité|connexion|authentification|validation)|(?:code|mot de passe) à usage unique` +
		`|codice (?:di )?(?:verifica|sicurezza|accesso|autenticazione|monouso)` +
		`|código de (?:verificación|seguridad|acceso|inicio de sesión)`)
	// Also used for bookings and vouchers. These need a nearby warning or
	// expiry, and only plain digits are removed.
	sharedPhrase = regexp.MustCompile(`(?i)confirmation code|\byour (?:code|pin)\b|\bcode:|bestätigungscode|\b(?:ihr|dein) code\b|code de confirmation|votre code|codice di conferma|código de confirmación`)
	codeWarning  = regexp.MustCompile(`(?i)\bverify\b|\bexpires?\b|valid for \d+ min|(?:do not|don['’]t|never) share|verifizieren|läuft .{0,20}ab|\d+ minuten gültig|nicht weiter|\bexpire|ne (?:le )?partagez|\bscade\b|non condivider|\bcaduca\b|no (?:lo )?compartas`)

	// “Your Example code is 1234” names a service. The same sentence about a
	// parcel or voucher names a purpose.
	namedCode = regexp.MustCompile(`(?i)\bis your (?:[\p{L}\d.&-]+ ){0,3}code\b|\byour (?:[\p{L}\d.&-]+ ){0,3}code is\b`)
	otherCode = regexp.MustCompile(`(?i)book|reserv|confirm|pick-?up|collect|parcel|locker|track|discount|promo|coupon|voucher|gift|referral|invit|door|gate|entry|access|post|zip|dress`)
	slackCode = regexp.MustCompile(`(?i)confirmation code:? [A-Z0-9]{3}-[A-Z0-9]{3}\b`)

	digitCode   = regexp.MustCompile(`\b(?:[A-Z]{1,3}-)?\d(?:[ \x{00A0}-]?\d){3,9}\b`)
	groupedCode = regexp.MustCompile(`\b[A-Z0-9]{3,5}-[A-Z0-9]{3,5}\b`)
	mixedCode   = regexp.MustCompile(`\b[A-Za-z0-9]{4,12}\b`)

	mailLink   = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"')\]]+`)
	secretLink = regexp.MustCompile(`(?i)reset|recover|passw|magic|one-?time|\botp\b|verif|activat`)
	linkPhrase = regexp.MustCompile(`(?i)(?:reset|recover|change|choose|set)(?: up)?(?: your| a| my| the)?(?: new)? password|forg[oe]t(?:ten)?(?: your)? password|magic link|(?:log|sign)[ -]?in link|(?:click|tap|use|follow|button|link)\b.{0,60}\b(?:log|sign)[ -]?in\b` +
		`|(?:confirm|verify|activate)(?: your| this)?(?: new)? (?:e-?mail|account|address|identity)` +
		`|(?:passwort|kennwort) (?:zurücksetzen|zurückzusetzen|ändern|vergessen)|anmelde-?link|(?:konto|e-mail(?:-adresse)?|adresse) (?:zu )?(?:bestätigen|verifizieren|aktivieren)` +
		`|réinitialis\p{L}* .{0,20}mot de passe|lien de connexion|(?:confirme[rz]|vérifie[rz]|active[rz]) .{0,15}(?:compte|adresse)` +
		`|(?:reimposta|reimpostare) .{0,15}password|link di accesso|restablecer .{0,15}contraseña|enlace de (?:acceso|inicio)`)
)

func near(marks [][]int, at, before, after int) bool {
	for _, m := range marks {
		if at >= m[0]-before && at <= m[1]+after {
			return true
		}
	}
	return false
}

// Without a digit only an all-capitals word can be a code. Ordinary words
// around the phrase stay readable.
func codeLike(s string) bool {
	return strings.ContainsFunc(s, unicode.IsDigit) || s == strings.ToUpper(s)
}

var invisible = strings.NewReplacer("\u200b", "", "\u2060", "", "\ufeff", "", "\u00ad", "")

// aboutCode reports whether the subject announces a login code.
func aboutCode(subject, body string) bool {
	named := namedCode.FindString(subject)
	return codePhrase.MatchString(subject) || named != "" && !otherCode.MatchString(named) || slackCode.MatchString(subject) || sharedPhrase.MatchString(subject) && codeWarning.MatchString(subject+"\n"+body)
}

// redactMail returns a subject and body that are safe to show a model. A
// subject about a code or reset covers the whole body, which may never
// repeat the phrase. Links go even if the owner lets the model read codes.
func redactMail(subject, body string, keepCodes bool) (string, string) {
	body = invisible.Replace(body)
	code := aboutCode(subject, body)
	link := linkPhrase.MatchString(subject)
	safeSubject, _ := redactText(subject, false, false, keepCodes)
	safeBody, _ := redactText(body, code, code || link, keepCodes)
	return safeSubject, safeBody
}

// redactText also returns the codes it removed, in their order by shape.
func redactText(text string, everyCode, everyLink, keepCodes bool) (string, []string) {
	phrases := linkPhrase.FindAllStringIndex(text, -1)
	codes := codePhrase.FindAllStringIndex(text, -1)
	replace := func(re *regexp.Regexp, with string, remove func(start int, match string) bool) {
		var out strings.Builder
		last := 0
		for _, m := range re.FindAllStringIndex(text, -1) {
			if remove(m[0], text[m[0]:m[1]]) {
				out.WriteString(text[last:m[0]] + with)
				last = m[1]
			}
		}
		if last > 0 {
			text = out.String() + text[last:]
		}
	}
	// Links first. Their paths can contain tokens that look like codes.
	replace(mailLink, linkRemoved, func(at int, s string) bool {
		return everyLink || secretLink.MatchString(s) || near(phrases, at, 120, 300) || near(codes, at, 120, 300)
	})
	if keepCodes {
		return text, nil
	}
	var removed []string
	for _, re := range []*regexp.Regexp{digitCode, groupedCode, mixedCode} {
		marks := codePhrase.FindAllStringIndex(text, -1)
		links := mailLink.FindAllStringIndex(text, -1)
		var shared [][]int
		if re == groupedCode {
			shared = slackCode.FindAllStringIndex(text, -1)
		}
		if re == digitCode {
			for _, m := range namedCode.FindAllStringIndex(text, -1) {
				if !otherCode.MatchString(text[m[0]:m[1]]) {
					shared = append(shared, m)
				}
			}
			warnings := codeWarning.FindAllStringIndex(text, -1)
			for _, m := range sharedPhrase.FindAllStringIndex(text, -1) {
				if near(warnings, m[0], 200, 200) {
					shared = append(shared, m)
				}
			}
		}
		replace(re, codeRemoved, func(at int, s string) bool {
			if !codeLike(s) || near(links, at, 0, 0) || !everyCode && !near(marks, at, 80, 200) && !near(shared, at, 80, 120) {
				return false
			}
			removed = append(removed, s)
			return true
		})
	}
	return text, removed
}
