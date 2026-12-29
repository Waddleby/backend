package gateway

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/mcpclient"
)

var errEventChanged = errors.New("calendar event changed since review")

const mailBase = "https://gmail.googleapis.com/gmail/v1/users/me/"
const calendarBase = "https://www.googleapis.com/calendar/v3/"
const driveBase = "https://www.googleapis.com/drive/v3/"
const driveUpload = "https://www.googleapis.com/upload/drive/v3/files"

type driveText struct {
	metadata map[string]any
	text     string
}
type googleArgs map[string]any

func (a googleArgs) str(k string) string { v, _ := a[k].(string); return v }
func (a googleArgs) number(k string) int { v, _ := a[k].(float64); return int(v) }
func (a googleArgs) pagination(key string) url.Values {
	size := a.number("pageSize")
	if size == 0 {
		size = 10
	}
	v := url.Values{key: {strconv.Itoa(size)}}
	if next := a.str("pageToken"); next != "" {
		v.Set("pageToken", next)
	}
	return v
}

var resourceID = regexp.MustCompile(`^[A-Za-z0-9_+-][A-Za-z0-9_+.-]{0,510}$`)

func parseGoogle(service, tool, raw string) (googleArgs, error) {
	var args googleArgs
	if len(raw) > 8192 || json.Unmarshal([]byte(raw), &args) != nil || args == nil {
		return nil, errDenied
	}
	for _, spec := range googleTools[service] {
		if spec.name != tool {
			continue
		}
		count := 0
		for f := range strings.FieldsSeq(spec.fields) {
			name := strings.TrimSuffix(f, "!")
			v, ok := args[name]
			if !ok {
				if f != name {
					return nil, errDenied
				}
				continue
			}
			count++
			switch googleType(name) {
			case "integer":
				n, ok := v.(float64)
				if !ok || n < 1 || n > 1440 || n != float64(int(n)) || name == "pageSize" && n > 50 {
					return nil, errDenied
				}
			case "boolean":
				if _, ok := v.(bool); !ok {
					return nil, errDenied
				}
			case "array":
				xs, ok := v.([]any)
				if !ok || len(xs) < 1 || len(xs) > 25 {
					return nil, errDenied
				}
				for _, x := range xs {
					value, ok := x.(string)
					if !ok || strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n\x00") || name == "attendeeEmails" && !mailAddress(value) {
						return nil, errDenied
					}
				}
			default:
				str, ok := v.(string)
				if !ok || strings.ContainsRune(str, 0) || f != name && strings.TrimSpace(str) == "" {
					return nil, errDenied
				}
				if (name == "to" || name == "emailAddress") && str != "" && !mailAddress(str) {
					return nil, errDenied
				}
				if strings.HasSuffix(name, "Id") && name != "calendarId" && !resourceID.MatchString(str) {
					return nil, errDenied
				}
			}
		}
		if tool == "search_threads" && args.number("pageSize") > 10 || args["excludeContentSnippets"] == false {
			return nil, errDenied
		}
		if order := args.str("orderBy"); order != "" && ((service != "drive" || order != "lastModified") && (service != "calendar" || order != "startTime")) {
			return nil, errDenied
		}
		if _, ok := editorScopes[service]; ok && !validEditorArgs(tool, args) {
			return nil, errDenied
		}
		if service == "tasks" && !validTaskArgs(args) {
			return nil, errDenied
		}
		if service == "contacts" && !validContactQuery(tool, args) {
			return nil, errDenied
		}
		if service == "meet" {
			if _, err := meetInstant(args); err != nil {
				return nil, errDenied
			}
		}
		if count != len(args) {
			return nil, errDenied
		}
		return args, nil
	}
	return nil, errDenied
}

func (g googleReader) request(ctx context.Context, method, endpoint string, params url.Values, payload any) ([]byte, error) {
	if !g.current() {
		return nil, errDenied
	}
	var body io.Reader
	mime := "application/json"
	if payload != nil {
		if file, ok := payload.(driveText); ok {
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			meta, _ := json.Marshal(file.metadata)
			for _, item := range []struct{ typ, data string }{{"application/json; charset=UTF-8", string(meta)}, {"text/plain; charset=UTF-8", file.text}} {
				part, err := w.CreatePart(textproto.MIMEHeader{"Content-Type": {item.typ}})
				if err != nil {
					return nil, err
				}
				if _, err = io.WriteString(part, item.data); err != nil {
					return nil, err
				}
			}
			if err := w.Close(); err != nil {
				return nil, err
			}
			body = &buf
			mime = "multipart/related; boundary=" + w.Boundary()
		} else if text, ok := payload.(string); ok {
			body = strings.NewReader(text)
			mime = "text/plain; charset=utf-8"
		} else {
			b, err := json.Marshal(payload)
			if err != nil {
				return nil, errDenied
			}
			body = bytes.NewReader(b)
		}
	}
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, errDenied
	}
	if body != nil {
		req.Header.Set("Content-Type", mime)
	}
	if g.ifMatch != "" && (method == "PATCH" || method == "DELETE") {
		req.Header.Set("If-Match", g.ifMatch)
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	res, err := noRedirect.Do(req)
	if err != nil {
		return nil, mcpclient.TransportError(err)
	}
	defer func() { _ = res.Body.Close() }()
	if delay, ok := mcpclient.RetryAfter(res, time.Now()); ok {
		return nil, delay
	}
	switch res.StatusCode {
	case http.StatusPreconditionFailed:
		if g.ifMatch != "" {
			return nil, errEventChanged
		}
	case 404:
		return nil, errGmailMissing
	case 401:
		return nil, mcpclient.ErrSignIn
	case 403:
		var refusal struct {
			Error struct {
				Details []struct {
					Reason string `json:"reason"`
				} `json:"details"`
			} `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 8192))
		if json.Unmarshal(raw, &refusal) == nil {
			for _, d := range refusal.Error.Details {
				if d.Reason == "SERVICE_DISABLED" {
					return nil, mcpclient.ErrServiceDisabled
				}
			}
		}
		return nil, mcpclient.ErrAccessDenied
	case 400:
		return nil, errGoogleArguments
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, mcpclient.ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, mcpclient.ErrUnavailable
	}
	return data, nil
}

var errGoogleArguments = errors.New("invalid Google API parameters")

func (g googleReader) json(ctx context.Context, method, endpoint string, params url.Values, payload any) (string, error) {
	raw, err := g.request(ctx, method, endpoint, params, payload)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return `{"status":"completed"}`, nil
	}
	if len(raw) > 48<<10 {
		return "", errGoogleLarge
	}
	if !jsontext.Value(raw).IsValid() {
		return "", mcpclient.ErrUnavailable
	}
	return string(raw), nil
}

var errGoogleLarge = errors.New("oversized Google result")

func (g googleReader) google(ctx context.Context, service, name, args, zone string) (string, error) {
	a, err := parseGoogle(service, name, args)
	if err != nil {
		return "", errGoogleArguments
	}
	var result string
	switch service {
	case "docs", "slides", "sheets":
		result, err = g.editor(ctx, service, name, a)
	case "tasks":
		result, err = g.tasks(ctx, name, a)
	case "contacts":
		result, err = g.contacts(ctx, name, a)
	case "meet":
		snapshot, e := g.meet(ctx, a, name == "read_meet_transcript")
		if e != nil {
			return "", e
		}
		result, err = encode(snapshot)
	case "gmail":
		result, err = g.mailTool(ctx, name, a)
	case "calendar":
		result, err = g.calendarTool(ctx, name, a, zone)
	case "drive":
		result, err = g.driveTool(ctx, name, a)
	default:
		return "", errDenied
	}
	if len(result) > 48<<10 {
		return "", errGoogleLarge
	}
	return result, err
}
