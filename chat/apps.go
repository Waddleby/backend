package chat

import "context"

func (s *Store) Apps(ctx context.Context) (Page, error) {
	page := Page{Mode: ProtocolMode, Messages: []Message{}, Apps: &AppCatalog{}}
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&page.ChatID); err != nil {
		return Page{}, err
	}
	if s.LinkedApps != nil {
		apps, err := s.LinkedApps(ctx)
		if err != nil {
			return Page{}, err
		}
		page.Apps = apps
	}
	var err error
	page.Linked, err = s.Linked(ctx)
	return page, err
}
