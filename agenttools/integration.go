package agenttools

import (
	"regexp"
	"strings"
)

// Integration IDs are exact account routes. Only capability and schema
// checks may strip the slot. Approval digests always bind the complete ID.
var accountRoute = regexp.MustCompile("^(google|github|linear|notion|slack|homeassistant|discord|t3code)_[a-f0-9]{16}$")

// Service names the connected service of a tool account, such as gmail for
// google_0123456789abcdef.gmail and weather for weather_0123456789abcdef.
func Service(account string) string {
	id, product, _ := strings.Cut(account, ".")
	if product != "" && product != "shared" {
		return product
	}
	service, _, _ := strings.Cut(id, "_")
	return service
}

func Provider(id string) string {
	if match := accountRoute.FindStringSubmatch(id); match != nil {
		return match[1]
	}
	return id
}
