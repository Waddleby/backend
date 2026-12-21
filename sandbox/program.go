package sandbox

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

const Fence = "```waddleby\n"

type Read struct {
	Account   string         `json:"account"`
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments"`
}
type Program struct {
	Language    string   `json:"language,omitempty"`
	Files       []string `json:"files,omitempty"`
	Commitments bool     `json:"commitments,omitempty"`
	Tasks       bool     `json:"tasks,omitempty"`
	Reads       []Read   `json:"reads,omitempty"`
	Code        string   `json:"-"`
}
type Result struct {
	Alert  bool           `json:"alert,omitzero"`
	Export *Export        `json:"export,omitempty"`
	Log    []string       `json:"log,omitempty"`
	HTML   string         `json:"html"`
	State  map[string]any `json:"state,omitempty"`
}
type Environment struct {
	Preview     bool                `json:"preview"`
	Storage     map[string]string   `json:"-"`
	Files       []map[string]string `json:"files"`
	Commitments []map[string]string `json:"commitments"`
	State       map[string]any      `json:"state"`
	Sources     []any               `json:"sources"`
	Tasks       []map[string]string `json:"tasks"`
	Input       map[string]string   `json:"input"`
	Action      string              `json:"action"`
	Now         string              `json:"now"`
}

var name = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,79}$`)

// Only an explicit, standalone program is runnable. Fenced examples in
// ordinary notes cannot acquire a run or grant by being opened.
func Parse(text string) (Program, error) {
	var p Program
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if !strings.HasPrefix(text, Fence) || !strings.HasSuffix(text, "\n```") {
		return p, errInvalid
	}
	manifest, code, ok := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(text, Fence), "\n```"), "\n")
	if !ok || !strings.HasPrefix(manifest, "{") || len(text) > 16000 || strings.TrimSpace(code) == "" || strings.Contains(code, "```") || json.Unmarshal([]byte(manifest), &p, json.RejectUnknownMembers(true)) != nil || len(p.Reads) > 4 || len(p.Files) > 3 || !slices.Contains([]string{"", "python", "javascript"}, p.Language) {
		return Program{}, errInvalid
	}
	for _, r := range p.Reads {
		if !name.MatchString(r.Account) || !name.MatchString(r.Tool) || r.Arguments == nil {
			return Program{}, errInvalid
		}
		b, err := json.Marshal(r.Arguments)
		if err != nil || len(b) > 4096 {
			return Program{}, errInvalid
		}
	}
	p.Code = code
	return p, nil
}

func (p Program) Run(ctx context.Context, env Environment) (Result, error) {
	var result Result
	var data []byte
	var err error
	if p.Language == "python" {
		data, err = executePython(ctx, p.Code, env)
	} else {
		data, err = execute(ctx, p.Code, env)
	}
	if err != nil {
		return result, err
	}
	if json.Unmarshal(data, &result, json.RejectUnknownMembers(true)) != nil || strings.TrimSpace(result.HTML) == "" {
		return Result{}, errInvalid
	}
	if len(result.Log) > 16 {
		return Result{}, errInvalid
	}
	for _, line := range result.Log {
		if len(line) > 512 {
			return Result{}, errInvalid
		}
	}
	result.HTML, err = clean(result.HTML)
	return result, err
}

// Reject active content before either WebKit or a browser sees it. Never
// pass through URL attributes, scripts, handlers, embeds or foreign namespaces.
var tags = strings.Fields("style aside article section header footer main nav div span strong b i small em code pre blockquote details summary h1 h2 h3 h4 h5 h6 hr p br ul ol li dl dt dd label button input textarea select option optgroup fieldset legend output progress meter table caption thead tbody tfoot th tr td time figure figcaption")
var attrs = strings.Fields("id class style title aria-label aria-hidden role for type name value placeholder checked disabled selected readonly min max step maxlength rows cols colspan rowspan open data-action")
var ErrMarkup = errors.New("unsupported markup")

func clean(source string) (string, error) {
	t := html.NewTokenizer(strings.NewReader(source))
	var b bytes.Buffer
	style := false
	for range 3000 {
		kind := t.Next()
		if kind == html.ErrorToken {
			if style || b.Len() == 0 || b.Len() > 32<<10 {
				return "", ErrMarkup
			}
			return b.String(), nil
		}
		if kind == html.CommentToken {
			continue
		}
		token := t.Token()
		if kind == html.TextToken {
			if style {
				if strings.ContainsAny(token.Data, "<@\\") || strings.Contains(strings.ToLower(token.Data), "url(") {
					return "", ErrMarkup
				}
				b.WriteString(token.Data)
			} else {
				b.WriteString(html.EscapeString(token.Data))
			}
			continue
		}
		if !slices.Contains(tags, token.Data) {
			return "", ErrMarkup
		}
		if token.Data == "style" {
			if kind == html.SelfClosingTagToken {
				return "", ErrMarkup
			}
			style = kind == html.StartTagToken
		}
		for _, a := range token.Attr {
			if !slices.Contains(attrs, a.Key) || a.Namespace != "" {
				return "", ErrMarkup
			}
			if a.Key == "style" && (strings.ContainsAny(a.Val, "@\\") || strings.Contains(strings.ToLower(a.Val), "url(")) {
				return "", ErrMarkup
			}
			if (a.Key == "data-action" || a.Key == "name") && !name.MatchString(a.Val) {
				return "", ErrMarkup
			}
			if a.Key == "type" && token.Data == "input" && !slices.Contains([]string{"text", "number", "range", "date", "time", "checkbox", "radio", "color", "search"}, a.Val) {
				return "", ErrMarkup
			}
		}
		b.WriteString(token.String())
	}
	return "", ErrMarkup
}
func ValidAction(s string) bool { return name.MatchString(s) }
