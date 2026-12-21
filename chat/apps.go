package chat

import "context"

// AppCatalog is the read-only paired-device projection. Credentials, discovery
// schemas, endpoints, approval contents and settings sessions stay in the console.
// AppSetup carries display-only settings. It never exposes channel IDs,
// credentials, review arguments or links supplied by the connector.
type AppSetup struct {
	Authorization string       `json:"authorization"`
	Service       string       `json:"service"`
	Title         string       `json:"title"`
	Symbol        string       `json:"symbol"`
	Warning       string       `json:"warning"`
	Description   string       `json:"description"`
	Profiles      []AppProfile `json:"profiles"`
}
type AppProfile struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Summary   string `json:"summary"`
	Connected bool   `json:"connected"`
}
type AppCatalog struct {
	Setups   []AppSetup  `json:"setups,omitempty"`
	Settings bool        `json:"settings"`
	Items    []LinkedApp `json:"items"`
}
type LinkedApp struct {
	Writes   []string `json:"writes,omitempty"`
	Actions  []string `json:"actions,omitempty"`
	Revision string   `json:"revision,omitempty"`
	Title    string   `json:"title"`
	Symbol   string   `json:"symbol"`
	Warning  string   `json:"warning,omitempty"`
	Events   bool     `json:"events,omitzero"`
	ID       string   `json:"id"`
	Service  string   `json:"service"`
	Label    string   `json:"label"`
	Tools    int      `json:"tools"`
	Reads    int      `json:"reads"`
	Review   int      `json:"review"`
	Poll     bool     `json:"poll"`
	Issue    string   `json:"issue,omitempty"`
}

func (s *Store) Apps(ctx context.Context) (Page, error) {
	page := Page{Mode: ProtocolMode, Messages: []Message{}, Apps: &AppCatalog{}}
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&page.ChatID); err != nil {
		return Page{}, err
	}
	if s.LinkedApps != nil {
		apps, err := s.LinkedApps()
		if err != nil {
			return Page{}, err
		}
		page.Apps = apps
	}
	return page, nil
}
