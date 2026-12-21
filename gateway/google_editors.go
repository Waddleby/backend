package gateway

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"uuid"

	"waddleby.local/waddleby/connector"
)

const docsBase = "https://docs.googleapis.com/v1/documents"
const sheetsBase = "https://sheets.googleapis.com/v4/spreadsheets"
const slidesBase = "https://slides.googleapis.com/v1/presentations"

var editorScopes = map[string]string{"docs": "documents", "sheets": "spreadsheets", "slides": "presentations"}

type googleObject = map[string]any

var sheetArea = regexp.MustCompile(`^([\pL\pN _.()-]{1,80})!([A-Z]{1,3})([1-9][0-9]{0,6})(?::([A-Z]{1,3})([1-9][0-9]{0,6}))?$`)

type gridArea struct {
	tab            string
	col, row, w, h int
}

func column(s string) int {
	n := 0
	for _, r := range s {
		n = n*26 + int(r-'A') + 1
	}
	return n
}
func (g gridArea) cell(x, y int) string {
	name := ""
	for n := g.col + x; n > 0; n = (n - 1) / 26 {
		name = string(rune('A'+(n-1)%26)) + name
	}
	return name + strconv.Itoa(g.row+y)
}
func grid(s string) (gridArea, bool) {
	m := sheetArea.FindStringSubmatch(s)
	if m == nil || m[1] != strings.TrimSpace(m[1]) {
		return gridArea{}, false
	}
	if m[4] == "" {
		m[4], m[5] = m[2], m[3]
	}
	row, _ := strconv.Atoi(m[3])
	end, _ := strconv.Atoi(m[5])
	g := gridArea{m[1], column(m[2]), row, column(m[4]) - column(m[2]) + 1, end - row + 1}
	return g, g.w > 0 && g.h > 0 && g.w*g.h <= 100
}
func matrix(raw string) ([][]any, bool) {
	var rows [][]any
	if json.Unmarshal([]byte(raw), &rows) != nil || len(rows) == 0 || len(rows[0]) == 0 || len(rows)*len(rows[0]) > 100 {
		return nil, false
	}
	for _, r := range rows {
		if len(r) != len(rows[0]) {
			return nil, false
		}
		for _, v := range r {
			switch t := v.(type) {
			case float64, bool:
			case string:
				if strings.HasPrefix(strings.TrimSpace(t), "=") {
					return nil, false
				}
			default:
				return nil, false
			}
		}
	}
	return rows, true
}
func validEditorArgs(tool string, a googleArgs) bool {
	if len(a.str("title")) > 240 || strings.ContainsAny(a.str("title"), "\r\n") {
		return false
	}
	switch tool {
	case "read_range", "update_range":
		g, ok := grid(a.str("range"))
		if !ok {
			return false
		}
		if tool == "update_range" {
			for _, k := range []string{"before", "after"} {
				v, ok := matrix(a.str(k))
				if !ok || len(v) != g.h || len(v[0]) != g.w {
					return false
				}
			}
		}
	case "create_spreadsheet":
		_, ok := matrix(a.str("rows"))
		return ok
	case "create_presentation", "append_slides":
		slides := strings.Split(a.str("outline"), "\n\n")
		if len(slides) > 12 {
			return false
		}
		for _, s := range slides {
			if strings.TrimSpace(s) == "" || len(s) > 1400 {
				return false
			}
		}
	}
	return true
}
func (g googleReader) sheet(ctx context.Context, name string, a googleArgs) (string, error) {
	if name == "create_spreadsheet" {
		values, _ := matrix(a.str("rows"))
		var rows []googleObject
		for _, row := range values {
			var cells []googleObject
			for _, v := range row {
				key := "stringValue"
				switch v.(type) {
				case float64:
					key = "numberValue"
				case bool:
					key = "boolValue"
				}
				cells = append(cells, googleObject{"userEnteredValue": googleObject{key: v}})
			}
			rows = append(rows, googleObject{"values": cells})
		}
		return g.json(ctx, "POST", sheetsBase, url.Values{"fields": {"spreadsheetId,spreadsheetUrl"}}, googleObject{"properties": googleObject{"title": a.str("title")}, "sheets": []googleObject{{"data": []googleObject{{"rowData": rows}}}}})
	}
	area, _ := grid(a.str("range"))
	endpoint := sheetsBase + "/" + a.str("fileId") + "/values/" + url.PathEscape("'"+area.tab+"'!"+area.cell(0, 0)+":"+area.cell(area.w-1, area.h-1))
	var page struct {
		Values [][]any `json:"values"`
	}
	if err := g.read(ctx, endpoint, url.Values{"valueRenderOption": {"FORMULA"}}, &page); err != nil {
		return "", err
	}
	values := make([][]any, area.h)
	for i := range values {
		values[i] = make([]any, area.w)
		for j := range values[i] {
			values[i][j] = ""
			if i < len(page.Values) && j < len(page.Values[i]) {
				values[i][j] = page.Values[i][j]
			}
		}
	}
	if name == "read_range" {
		return encode(googleObject{"range": a.str("range"), "values": values})
	}
	before, _ := matrix(a.str("before"))
	if !reflect.DeepEqual(before, values) {
		return "", errEventChanged
	}
	after, _ := matrix(a.str("after"))
	// Sheets has no requiredRevisionId. Check immediately before the one RAW write.
	return g.json(ctx, "PUT", endpoint, url.Values{"valueInputOption": {"RAW"}}, googleObject{"values": after})
}

type textRun struct {
	Run *struct {
		Content string `json:"content"`
	} `json:"textRun"`
}

func textOf(parts []textRun) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Run != nil {
			b.WriteString(p.Run.Content)
		}
	}
	return b.String()
}
func (g googleReader) editor(ctx context.Context, service, name string, a googleArgs) (string, error) {
	if service == "sheets" {
		return g.sheet(ctx, name, a)
	}
	base, idField := docsBase, "documentId"
	if service == "slides" {
		base, idField = slidesBase, "presentationId"
	}
	id, rev := a.str("fileId"), a.str("revision")
	switch name {
	case "read_document":
		var doc struct {
			Title    string `json:"title"`
			Revision string `json:"revisionId"`
			Body     struct {
				Content []struct {
					Paragraph struct {
						Elements []textRun `json:"elements"`
					} `json:"paragraph"`
				} `json:"content"`
			} `json:"body"`
		}
		if err := g.read(ctx, base+"/"+id, url.Values{"fields": {"title,revisionId,body(content(paragraph(elements(textRun(content)))))"}}, &doc); err != nil {
			return "", err
		}
		var text strings.Builder
		for _, para := range doc.Body.Content {
			text.WriteString(textOf(para.Paragraph.Elements))
		}
		return encode(googleObject{"title": doc.Title, "revision": doc.Revision, "text": text.String()})
	case "read_presentation":
		var deck struct {
			Title    string `json:"title"`
			Revision string `json:"revisionId"`
			Slides   []struct {
				Elements []struct {
					Shape struct {
						Text struct {
							Elements []textRun `json:"textElements"`
						} `json:"text"`
					} `json:"shape"`
				} `json:"pageElements"`
			} `json:"slides"`
		}
		if err := g.read(ctx, base+"/"+id, url.Values{"fields": {"title,revisionId,slides(pageElements(shape(text(textElements(textRun(content))))))"}}, &deck); err != nil {
			return "", err
		}
		slides := []string{}
		for _, p := range deck.Slides {
			var text []string
			for _, el := range p.Elements {
				if t := textOf(el.Shape.Text.Elements); t != "" {
					text = append(text, t)
				}
			}
			slides = append(slides, strings.Join(text, "\n"))
		}
		return encode(googleObject{"title": deck.Title, "revision": deck.Revision, "slides": slides})
	}
	create := id == ""
	if create {
		raw, err := g.request(ctx, "POST", base, url.Values{"fields": {idField + ",revisionId"}}, googleObject{"title": a.str("title")})
		if err != nil {
			return "", err
		}
		var created map[string]string
		if json.Unmarshal(raw, &created) != nil || !resourceID.MatchString(created[idField]) || created["revisionId"] == "" {
			return "", errors.New("creation could not be verified")
		}
		id, rev = created[idField], created["revisionId"]
	}
	var ops []googleObject
	switch name {
	case "create_document":
		ops = []googleObject{{"insertText": googleObject{"location": googleObject{"index": 1}, "text": a.str("body")}}}
	case "replace_document_text", "replace_slide_text":
		ops = []googleObject{{"replaceAllText": googleObject{"containsText": googleObject{"text": a.str("before"), "matchCase": true}, "replaceText": a.str("after")}}}
	default:
		for slide := range strings.SplitSeq(a.str("outline"), "\n\n") {
			heading, body, _ := strings.Cut(slide, "\n")
			uid := "w_" + uuid.NewV4().String()
			var placeholders []googleObject
			for _, k := range []string{"TITLE", "BODY"} {
				placeholders = append(placeholders, googleObject{"layoutPlaceholder": googleObject{"type": k, "index": 0}, "objectId": uid + k})
			}
			ops = append(ops, googleObject{"createSlide": googleObject{"objectId": uid, "slideLayoutReference": googleObject{"predefinedLayout": "TITLE_AND_BODY"}, "placeholderIdMappings": placeholders}})
			if heading != "" {
				ops = append(ops, googleObject{"insertText": googleObject{"objectId": uid + "TITLE", "text": heading}})
			}
			if body != "" {
				ops = append(ops, googleObject{"insertText": googleObject{"objectId": uid + "BODY", "text": body}})
			}
		}
	}
	raw, err := g.request(ctx, "POST", base+"/"+id+":batchUpdate", nil, googleObject{"writeControl": googleObject{"requiredRevisionId": rev}, "requests": ops})
	if err != nil {
		if !create && errors.Is(err, errGoogleArguments) {
			return "", errEventChanged
		}
		return "", err
	}
	return encode(googleObject{"fileId": id, "response": jsontext.Value(raw)})
}

func editorApproval(tool string, read bool, card *connector.ApprovalCard, v connector.ApprovalFields) {
	if read {
		return
	}
	card.Confirm = readable(tool)
	v.Show(card, "Title", "title")
	v.Show(card, "File ID", "fileId")
	region := v.Take("range")
	card.Add("Range", region)
	if tool == "update_range" || tool == "create_spreadsheet" {
		area := gridArea{col: 1, row: 1}
		var before, after [][]any
		if tool == "update_range" {
			area, _ = grid(region)
			before, _ = matrix(v.Take("before"))
			after, _ = matrix(v.Take("after"))
		} else {
			after, _ = matrix(v.Take("rows"))
		}
		for i, row := range after {
			for j, value := range row {
				change, _ := encode(value)
				if before != nil {
					previous, _ := encode(before[i][j])
					change = previous + " → " + change
				}
				card.Add(area.cell(j, i), change)
			}
		}
	} else {
		v.Show(card, "Before · all exact matches", "before")
		v.Show(card, "After", "after")
		v.Show(card, "Text", "body")
		for i, slide := range strings.Split(v.Take("outline"), "\n\n") {
			card.Add(fmt.Sprintf("Slide %d", i+1), slide)
		}
	}
	if v.Take("revision") != "" {
		card.Add("Version", "Only if unchanged")
	}
}
