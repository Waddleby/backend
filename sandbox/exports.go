package sandbox

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/goregular"
)

// Guests supply plain cells only. The host owns every filename, relationship
// and XML element. No formulas, links, macros or binary guest attachments.
type Export struct {
	Format string     `json:"format"`
	Title  string     `json:"title"`
	Rows   [][]string `json:"rows"`
}
type Download struct {
	Format string `json:"format"`
	Data   []byte `json:"data"`
}

func (e *Export) Render() (*Download, error) {
	if e == nil {
		return nil, nil
	}
	if len(e.Rows) < 1 || len(e.Rows) > 200 || len(e.Title) > 240 || e.Title == "" {
		return nil, errInvalid
	}
	for _, r := range e.Rows {
		if len(r) == 0 || len(r) > 26 {
			return nil, errInvalid
		}
	}
	var out bytes.Buffer
	switch e.Format {
	case "pdf":
		pdf := fpdf.New("P", "mm", "A4", "")
		pdf.SetMargins(20, 20, 20)
		pdf.AddUTF8FontFromBytes("Go", "", goregular.TTF)
		pdf.AddPage()
		pdf.SetFont("Go", "", 20)
		pdf.SetTextColor(24, 78, 138)
		pdf.MultiCell(170, 10, e.Title, "", "L", false)
		pdf.Ln(5)
		pdf.SetFont("Go", "", 11)
		pdf.SetTextColor(34, 51, 68)
		for _, r := range e.Rows {
			pdf.MultiCell(170, 6, strings.Join(r, "   |   "), "", "L", false)
			pdf.Ln(2)
		}
		if err := pdf.Output(&out); err != nil {
			return nil, err
		}
	case "docx", "xlsx", "pptx":
		parts := map[string]string{}
		if e.Format == "pptx" {
			if len(e.Rows) > 24 {
				return nil, errInvalid
			}
			if err := e.presentation(parts); err != nil {
				return nil, err
			}
		} else {
			e.office(parts)
		}
		w := zip.NewWriter(&out)
		names := make([]string, 0, len(parts))
		for name := range parts {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			f, err := w.Create(name)
			if err != nil {
				return nil, err
			}
			if _, err = io.WriteString(f, parts[name]); err != nil {
				return nil, err
			}
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
	default:
		return nil, errInvalid
	}
	if out.Len() > 96<<10 {
		return nil, errInvalid
	}
	return &Download{e.Format, out.Bytes()}, nil
}
func escaped(s string) string {
	var buf strings.Builder
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

const relNS = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
const packageNS = "http://schemas.openxmlformats.org/package/2006/relationships"
const mimeBase = "application/vnd.openxmlformats-officedocument."

func (e *Export) office(parts map[string]string) {
	path, kind := "word/document.xml", "wordprocessingml.document.main"
	var body strings.Builder
	extra := ""
	if e.Format == "docx" {
		body.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:rPr><w:b/><w:color w:val="184E8A"/><w:sz w:val="40"/></w:rPr><w:t>` + escaped(e.Title) + `</w:t></w:r></w:p>`)
		for _, row := range e.Rows {
			body.WriteString(`<w:p>`)
			for i, cell := range row {
				if i > 0 {
					body.WriteString(`<w:r><w:tab/></w:r>`)
				}
				for j, line := range strings.Split(cell, "\n") {
					if j > 0 {
						body.WriteString(`<w:r><w:br/></w:r>`)
					}
					body.WriteString(`<w:r><w:t xml:space="preserve">` + escaped(line) + `</w:t></w:r>`)
				}
			}
			body.WriteString("</w:p>")
		}
		parts[path] = body.String() + "</w:body></w:document>"
	} else {
		path, kind = "xl/workbook.xml", "spreadsheetml.sheet.main"
		const ns = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
		parts[path] = `<workbook xmlns="` + ns + `" xmlns:r="` + relNS + `"><sheets><sheet name="Data" sheetId="1" r:id="rId1"/></sheets></workbook>`
		parts["xl/_rels/workbook.xml.rels"] = `<Relationships xmlns="` + packageNS + `"><Relationship Id="rId1" Type="` + relNS + `/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`
		extra = `<Override PartName="/xl/worksheets/sheet1.xml" ContentType="` + mimeBase + `spreadsheetml.worksheet+xml"/>`
		body.WriteString(`<worksheet xmlns="` + ns + `"><cols><col min="1" max="26" width="24" customWidth="1"/></cols><sheetData>`)
		for i, row := range e.Rows {
			fmt.Fprintf(&body, `<row r="%d">`, i+1)
			for j, cell := range row {
				fmt.Fprintf(&body, `<c r="%c%d" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, 'A'+j, i+1, escaped(cell))
			}
			body.WriteString("</row>")
		}
		parts["xl/worksheets/sheet1.xml"] = body.String() + "</sheetData></worksheet>"
	}
	parts["_rels/.rels"] = `<Relationships xmlns="` + packageNS + `"><Relationship Id="rId1" Type="` + relNS + `/officeDocument" Target="` + path + `"/></Relationships>`
	parts["[Content_Types].xml"] = `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/` + path + `" ContentType="` + mimeBase + kind + `+xml"/>` + extra + "</Types>"
}

//go:embed deck.pptx
var deck []byte

func (e *Export) presentation(parts map[string]string) error {
	z, err := zip.NewReader(bytes.NewReader(deck), int64(len(deck)))
	if err != nil {
		return err
	}
	for _, file := range z.File {
		b, err := fs.ReadFile(z, file.Name)
		if err != nil {
			return err
		}
		parts[file.Name] = string(b)
	}
	const rels = "ppt/_rels/presentation.xml.rels"
	const pres = "ppt/presentation.xml"
	const types = "[Content_Types].xml"
	template := parts["ppt/slides/slide1.xml"]
	for i, row := range e.Rows {
		if len(row[0]) > 110 || len(strings.Join(row[1:], " ")) > 680 {
			return errInvalid
		}
		slide := fmt.Sprintf("slide%d.xml", i+1)
		parts["ppt/slides/"+slide] = strings.NewReplacer("WADDLE_HEADING", escaped(row[0]), "WADDLE_BODY", escaped(strings.Join(row[1:], " • ")), "WADDLE_NUMBER", escaped(e.Title)+"   /   "+strconv.Itoa(i+1)).Replace(template)
		if i == 0 {
			continue
		}
		parts["ppt/slides/_rels/"+slide+".rels"] = parts["ppt/slides/_rels/slide1.xml.rels"]
		id := "slide" + strconv.Itoa(i+1)
		parts[pres] = strings.Replace(parts[pres], "</p:sldIdLst>", fmt.Sprintf(`<p:sldId id="%d" r:id="%s"/></p:sldIdLst>`, 256+i, id), 1)
		parts[rels] = strings.Replace(parts[rels], "</Relationships>", `<Relationship Id="`+id+`" Type="`+relNS+`/slide" Target="slides/`+slide+`"/></Relationships>`, 1)
		parts[types] = strings.Replace(parts[types], "</Types>", `<Override PartName="/ppt/slides/`+slide+`" ContentType="`+mimeBase+`presentationml.slide+xml"/></Types>`, 1)
	}
	return nil
}
