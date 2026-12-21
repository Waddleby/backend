package gateway

import (
	"context"
	"net/mail"
	"net/url"
	"slices"
	"strings"
)

const peopleBase = "https://people.googleapis.com/v1/"

type contact struct {
	ID           string   `json:"contactId,omitempty"`
	Name         string   `json:"name"`
	Emails       []string `json:"emails"`
	Organization string   `json:"organization,omitempty"`
}
type googlePerson struct {
	Resource string `json:"resourceName"`
	Names    []struct {
		Name string `json:"displayName"`
	} `json:"names"`
	Emails []struct {
		Address string `json:"value"`
	} `json:"emailAddresses"`
	Orgs []struct {
		Name string `json:"name"`
	} `json:"organizations"`
}

func validContactQuery(tool string, a googleArgs) bool {
	if tool == "get_contact" {
		return resourceID.MatchString(a.str("contactId"))
	}
	q := strings.TrimSpace(a.str("query"))
	return len(q) > 0 && len(q) <= 200 && !strings.ContainsAny(q, "\r\n\x00")
}
func mailbox(raw string) string {
	if len(raw) > 512 || strings.ContainsAny(raw, "\r\n\x00") {
		return ""
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || len(addr.Address) > 254 {
		return ""
	}
	return strings.ToLower(addr.Address)
}
func (p googlePerson) project(saved bool) contact {
	var out contact
	if saved {
		if id, ok := strings.CutPrefix(p.Resource, "people/"); ok && resourceID.MatchString(id) {
			out.ID = id
		}
	}
	if len(p.Names) > 0 {
		out.Name = strings.Join(strings.Fields(p.Names[0].Name), " ")
	}
	if len(p.Orgs) > 0 {
		out.Organization = strings.Join(strings.Fields(p.Orgs[0].Name), " ")
	}
	for _, e := range p.Emails {
		if key := mailbox(e.Address); key != "" && !slices.Contains(out.Emails, key) {
			out.Emails = append(out.Emails, key)
		}
		if len(out.Emails) >= 12 {
			break
		}
	}
	return out
}

func (g googleReader) contacts(ctx context.Context, tool string, a googleArgs) (string, error) {
	if !validContactQuery(tool, a) {
		return "", errGoogleArguments
	}
	mask := "names,emailAddresses,organizations"
	if tool == "get_contact" {
		var person googlePerson
		id := a.str("contactId")
		if err := g.read(ctx, peopleBase+"people/"+id, url.Values{"personFields": {mask}, "sources": {"READ_SOURCE_TYPE_CONTACT"}}, &person); err != nil {
			return "", err
		}
		if person.Resource != "people/"+id {
			return "", errDenied
		}
		return encode(person.project(true))
	}
	endpoint := map[string]string{"search_contacts": "people:searchContacts", "search_other_contacts": "otherContacts:search", "search_directory": "people:searchDirectoryPeople"}[tool]
	if endpoint == "" {
		return "", errDenied
	}
	if tool == "search_other_contacts" {
		mask = "names,emailAddresses"
	}
	params := url.Values{"pageSize": {"10"}, "readMask": {mask}, "query": {""}}
	if tool == "search_directory" {
		params["sources"] = []string{"DIRECTORY_SOURCE_TYPE_DOMAIN_PROFILE", "DIRECTORY_SOURCE_TYPE_DOMAIN_CONTACT"}
	} else {
		// Both contact search endpoints require a cache warmup before a prefix search.
		if err := g.read(ctx, peopleBase+endpoint, params, &struct{}{}); err != nil {
			return "", err
		}
	}
	params.Set("query", strings.TrimSpace(a.str("query")))
	var page struct {
		Results []struct {
			Person googlePerson `json:"person"`
		} `json:"results"`
		People []googlePerson `json:"people"`
	}
	if err := g.read(ctx, peopleBase+endpoint, params, &page); err != nil {
		return "", err
	}
	if len(page.Results)+len(page.People) > 10 {
		return "", errDenied
	}
	for _, entry := range page.Results {
		page.People = append(page.People, entry.Person)
	}
	rows := []contact{}
	for _, person := range page.People {
		item := person.project(tool == "search_contacts")
		if item.Name != "" || len(item.Emails) != 0 {
			rows = append(rows, item)
		}
	}
	return encode(map[string]any{"contacts": rows})
}
