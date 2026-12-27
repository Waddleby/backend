package agenttools

import "regexp"

// Integration IDs are exact account routes. Only capability and schema
// checks may strip the slot. Approval digests always bind the complete ID.
var accountRoute = regexp.MustCompile("^(google|github|linear|notion|slack|homeassistant|discord|t3code)_[a-f0-9]{16}$")

func Provider(id string) string {
	if match := accountRoute.FindStringSubmatch(id); match != nil {
		return match[1]
	}
	return id
}
