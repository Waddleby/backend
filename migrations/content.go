package migrations

import (
	"context"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/content"
)

// Stream existing values without buffering a workspace of attachments in RAM.
// The same migration transaction validates the new keys before commit.
func exportContent(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SET LOCAL search_path=assistant,public;
 LOCK TABLE chat_automation,memory_records,personal_skills,chat_documents,document_history,chat_files IN ACCESS EXCLUSIVE MODE;
 SELECT pg_advisory_xact_lock(811922)`); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT 'identity',convert_to('Name: '||assistant_name||E'\nColor: '||assistant_color||E'\n','UTF8') FROM chat_automation
 UNION ALL SELECT 'memory',convert_to(body,'UTF8') FROM memory_records
 UNION ALL SELECT 'skills',convert_to('# '||title||E'\n\n'||body,'UTF8') FROM personal_skills
 UNION ALL SELECT 'documents',convert_to('# '||title||E'\n\n'||body,'UTF8') FROM chat_documents
 UNION ALL SELECT 'documents',convert_to('# '||title||E'\n\n'||body,'UTF8') FROM document_history
 UNION ALL SELECT 'attachments',original FROM chat_files
 UNION ALL SELECT 'previews',preview FROM chat_files WHERE preview IS NOT NULL
 UNION ALL SELECT 'excerpts',convert_to(excerpt,'UTF8') FROM chat_files`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var folder string
		var data []byte
		if err = rows.Scan(&folder, &data); err != nil {
			return err
		}
		if _, err = content.Kind(folder).Publish(data); err != nil {
			return err
		}
	}
	return rows.Err()
}
