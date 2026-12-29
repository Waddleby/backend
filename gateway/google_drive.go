package gateway

import (
	"context"
	"net/url"
	"strings"
	"unicode/utf8"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/mcpclient"
)

const driveFields = "id,name,mimeType,modifiedTime,createdTime,webViewLink,parents,trashed"

func (g googleReader) driveTool(ctx context.Context, name string, a googleArgs) (string, error) {
	params := a.pagination("pageSize")
	file := driveBase + "files/" + a.str("fileId")
	write := url.Values{"supportsAllDrives": {"true"}, "fields": {"id,name,webViewLink,trashed,modifiedTime,headRevisionId"}}
	body := map[string]any{}
	if title := a.str("title"); title != "" {
		body["name"] = title
	}
	if parent := a.str("parentId"); parent != "" {
		body["parents"] = []string{parent}
	}
	switch name {
	case "list_recent_files", "search_files":
		query := "trashed = false"
		if q := a.str("query"); q != "" {
			safe := strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(q)
			query += " and name contains '" + safe + "'"
		}
		params.Set("q", query)
		params.Set("orderBy", "modifiedTime desc")
		params.Set("fields", "nextPageToken,incompleteSearch,files("+driveFields+")")
		params.Set("supportsAllDrives", "true")
		params.Set("includeItemsFromAllDrives", "true")
		return g.json(ctx, "GET", driveBase+"files", params, nil)
	case "list_shared_drives":
		return g.json(ctx, "GET", driveBase+"drives", params, nil)
	case "get_shared_drive_metadata":
		return g.json(ctx, "GET", driveBase+"drives/"+a.str("sharedDriveId"), nil, nil)
	case "get_file_metadata":
		write.Set("fields", driveFields)
		return g.json(ctx, "GET", file, write, nil)
	case "get_file_permissions":
		params.Set("supportsAllDrives", "true")
		params.Set("fields", "nextPageToken,permissions(id,type,role,emailAddress,domain,displayName)")
		return g.json(ctx, "GET", file+"/permissions", params, nil)
	case "list_file_comments":
		params.Set("fields", "nextPageToken,comments(id,content,resolved,modifiedTime,author(displayName))")
		return g.json(ctx, "GET", file+"/comments", params, nil)
	case "list_file_revisions":
		return g.json(ctx, "GET", file+"/revisions", params, nil)
	case "read_file_content", "upload_file_revision":
		var meta struct {
			Type    string `json:"mimeType"`
			Trashed bool   `json:"trashed"`
		}
		if err := g.read(ctx, file, url.Values{"fields": {"mimeType,trashed"}, "supportsAllDrives": {"true"}}, &meta); err != nil {
			return "", err
		}
		if meta.Trashed {
			return "", errDenied
		}
		if name == "upload_file_revision" {
			if meta.Type != "text/plain" {
				return "", errDenied
			}
			write.Set("uploadType", "media")
			return g.json(ctx, "PATCH", driveUpload+"/"+a.str("fileId"), write, a.str("textContent"))
		}
		media := url.Values{"alt": {"media"}, "supportsAllDrives": {"true"}}
		switch meta.Type {
		case "application/vnd.google-apps.document", "application/vnd.google-apps.presentation":
			file += "/export"
			media = url.Values{"mimeType": {"text/plain"}}
		case "application/vnd.google-apps.spreadsheet":
			file += "/export"
			media = url.Values{"mimeType": {"text/csv"}}
		case "text/plain", "text/csv", "text/markdown", "application/json":
		default:
			return "", errGoogleArguments
		}
		b, err := g.request(ctx, "GET", file, media, nil)
		if err != nil {
			return "", err
		}
		if !utf8.Valid(b) {
			return "", mcpclient.ErrUnavailable
		}
		return encode(map[string]any{"fileContent": string(b), "firstSheetOnly": meta.Type == "application/vnd.google-apps.spreadsheet"})
	case "create_file":
		typ := a.str("mimeType")
		if typ == "" {
			typ = "text/plain"
		}
		if typ != "text/plain" && typ != "application/vnd.google-apps.folder" || typ != "text/plain" && a.str("textContent") != "" {
			return "", errGoogleArguments
		}
		body["mimeType"] = typ
		if a.str("textContent") != "" {
			write.Set("uploadType", "multipart")
			return g.json(ctx, "POST", driveUpload, write, driveText{body, a.str("textContent")})
		}
		return g.json(ctx, "POST", driveBase+"files", write, body)
	case "copy_file":
		return g.json(ctx, "POST", file+"/copy", write, body)
	case "update_file", "trash_file":
		for _, key := range []string{"description", "starred"} {
			if v, ok := a[key]; ok {
				body[key] = v
			}
		}
		if name == "trash_file" {
			body["trashed"] = true
		}
		if len(body) == 0 {
			return "", errDenied
		}
		return g.json(ctx, "PATCH", file, write, body)
	case "share_file":
		if !mailAddress(a.str("emailAddress")) {
			return "", errDenied
		}
		switch a.str("role") {
		case "reader", "commenter", "writer":
		default:
			return "", errDenied
		}
		return g.json(ctx, "POST", file+"/permissions", url.Values{"supportsAllDrives": {"true"}, "sendNotificationEmail": {"true"}}, map[string]any{"type": "user", "role": a["role"], "emailAddress": a["emailAddress"]})
	case "add_comment_reply", "resolve_comment_thread":
		if name == "resolve_comment_thread" {
			switch a.str("operation") {
			case "resolve", "reopen":
				body["action"] = a["operation"]
			default:
				return "", errDenied
			}
		} else {
			body["content"] = a["replyContent"]
		}
		return g.json(ctx, "POST", file+"/comments/"+a.str("commentId")+"/replies", url.Values{"fields": {"id,action"}}, body)
	}
	return "", errDenied
}

func driveApproval(tool string, read bool, card *connector.ApprovalCard, values connector.ApprovalFields) {
	if !read {
		card.Confirm = card.Title
	}
	card.Destructive = tool == "trash_file" || tool == "upload_file_revision"
	values.Show(card, "File", "title")
	values.Show(card, "File ID", "fileId")
	values.Show(card, "Share with", "emailAddress")
	values.Show(card, "Access", "role")
	values.Show(card, "Contents", "textContent")
}
