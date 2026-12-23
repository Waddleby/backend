package chat

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"image"
	"image/jpeg"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
)

func TestDocumentAndPreview(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	body, _ := z.Create("word/document.xml")
	if _, err := body.Write([]byte(`<doc xmlns:w="urn:test"><w:p><w:t>Hotel </w:t><w:t>confirmed</w:t></w:p></doc>`)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	text, err := docxText(b.Bytes())
	if err != nil || text != "Hotel confirmed\n" {
		t.Fatal(text, err)
	}
	if _, err = docxText([]byte("not an archive")); err == nil {
		t.Fatal("invalid docx")
	}
	b.Reset()
	if err = jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 12, 8)), nil); err != nil || !validPreview(b.Bytes()) || validPreview([]byte("text")) {
		t.Fatal("incorrect preview check", err)
	}
	for _, bad := range []string{"../test.txt", "file.pdf", "name\u202edoc.txt", "file.exe", "/test.txt", "secret:tag.txt"} {
		if (FileSpec{Name: bad, Kind: "text", Size: 1, Digest: strings.Repeat("a", 64)}).valid() {
			t.Fatal("invalid name", bad)
		}
	}
}

func checkFiles(f workspaceFixture) {
	t, ctx, s := f.t, f.ctx, f.store
	raw := bytes.Repeat([]byte("Hotel reference 783B\n"), 4500)
	id := newID()
	sum := sha256.Sum256(raw)
	spec := FileSpec{Name: "Booking.txt", Size: len(raw), Digest: hex.EncodeToString(sum[:]), Kind: "text"}
	cmd := Command{CommandID: id, Body: "Check the hotel details", File: &spec}
	part := func(i int, payload []byte, upload bool, want error) []byte {
		t.Helper()
		data, _ := json.Marshal(FilePart{ID: id, ChatID: f.chat, Topic: f.chat, Part: i, Data: payload})
		result, err := s.FilePart(ctx, data, upload)
		if !errors.Is(err, want) {
			t.Fatal(err, want)
		}
		if err != nil {
			return nil
		}
		return result.Part.Data
	}
	part(0, raw[:partSize], true, nil)
	part(0, raw[:partSize], true, nil)
	part(0, []byte("different"), true, ErrConflict)
	part(0, nil, false, ErrWorkChanged)
	if _, err := s.Send(ctx, cmd, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("incomplete send", err)
	}
	part(1, raw[partSize:], true, nil)
	for range 2 {
		page, err := s.Send(ctx, cmd, "")
		if err != nil || page.Messages[0].File == nil || !page.Messages[0].File.Clipped {
			t.Fatal("send", err)
		}
	}
	if _, err := s.Send(ctx, Command{CommandID: id, Body: cmd.Body}, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("lost file", err)
	}
	if !bytes.Equal(append(part(0, nil, false, nil), part(1, nil, false, nil)...), raw) {
		t.Fatal("round-trip")
	}
	j, err := s.claim(ctx)
	if j != nil && (len(j.connectors) != 0 || len(j.workerRevs) != 0) {
		t.Fatal("unrelated connector or private worker data in file context")
	}
	if err != nil || j == nil || j.file == nil || !j.file.Clipped || len(j.file.Text) != excerptLimit {
		t.Fatal("failed handoff", err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Summary", Detail: "## Hotel confirmation"}}
	f.complete(j, "Here is the summary.")
	task := newID()
	f.do(WorkChange{Action: "create_task", Title: "Check the reservation", CommandID: task}, nil)
	w := f.do(WorkChange{Action: "link_file", Status: task, Target: id, Rev: 1}, nil)
	if len(w.Files) == 0 || w.Files[0].Task != task {
		t.Fatal("task link")
	}
	f.do(WorkChange{Action: "link_file", Target: id, Rev: 1}, ErrWorkChanged)
	f.do(WorkChange{Action: "run", Target: task, Rev: 1}, nil)
	j, err = s.claim(ctx)
	if err != nil || j == nil || j.task != task || j.file == nil {
		t.Fatal("missing task context", err)
	}
	f.complete(j, "The hotel is confirmed.")
	j = f.send("", "Unrelated question")
	if j.file != nil {
		t.Fatal("unrelated turn got attachment")
	}
	f.complete(j, "Okay.")
	// The other device has no local draft. Fetch the promoted preview, not
	// the full-resolution original, and refuse reads in another topic.
	var img bytes.Buffer
	if err := jpeg.Encode(&img, image.NewGray(image.Rect(0, 0, 30, 18)), nil); err != nil {
		t.Fatal(err)
	}
	id = newID()
	original := append(bytes.Clone(img.Bytes()), 0)
	for _, preview := range []bool{false, true} {
		payload := original
		if preview {
			payload = img.Bytes()
		}
		data, _ := json.Marshal(FilePart{ID: id, ChatID: f.chat, Topic: f.chat, Preview: preview, Data: payload})
		if _, err = s.FilePart(ctx, data, true); err != nil {
			t.Fatal(err)
		}
	}
	digest := sha256.Sum256(original)
	cmd.VoiceRequest = true
	if _, err = s.Send(ctx, cmd, ""); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("a call handed off a document", err)
	}
	// The worker sees the picture that the caller was showing.
	page, err := s.Send(ctx, Command{CommandID: id, Body: "Read this", VoiceRequest: true, File: &FileSpec{Name: "Image.jpg", Kind: "image", Size: len(original), Digest: hex.EncodeToString(digest[:])}}, "")
	if err != nil || page.Messages[0].File.ThumbnailSize != img.Len() {
		t.Fatal("missing thumbnail", err)
	}
	for _, topic := range []string{f.chat, newID()} {
		data, _ := json.Marshal(FilePart{ID: id, ChatID: f.chat, Topic: topic, Thumbnail: true})
		imagePage, err := s.FilePart(ctx, data, false)
		if topic == f.chat && (err != nil || !bytes.Equal(imagePage.Part.Data, img.Bytes())) || topic != f.chat && !errors.Is(err, ErrWorkChanged) {
			t.Fatal("thumbnail lookup", err)
		}
	}
	j, err = s.claim(ctx)
	if err != nil || j == nil || !j.voiceRequest || j.file == nil || !bytes.Equal(j.file.JPEG, img.Bytes()) {
		t.Fatal("handoff lost its picture", err)
	}
	f.complete(j, "Checked.")
	// A client can supply a partial extract even when it fits the server limit.
	id = newID()
	data := []byte("Partial booking details")
	part(0, data, true, nil)
	hash := sha256.Sum256(data)
	cmd = Command{CommandID: id, Body: "Review this extract", File: &FileSpec{Name: "extract.txt", Kind: "text", Size: len(data), Digest: hex.EncodeToString(hash[:]), Clipped: true}}
	for range 2 {
		page, err := s.Send(ctx, cmd, "")
		if err != nil || len(page.Messages) != 1 || page.Messages[0].File == nil || !page.Messages[0].File.Clipped {
			t.Fatal("client clipping marker lost", err)
		}
	}
	j, err = s.claim(ctx)
	if err != nil || j == nil || j.file == nil || !j.file.Clipped {
		t.Fatal("missing clip warning", err)
	}
	f.complete(j, "Please verify the extract.")
}

func TestTextExcerptUTF8(t *testing.T) {
	prefix := strings.Repeat("x", excerptLimit-1)
	if got, clipped := textExcerpt([]byte(prefix + "🎈")); !clipped || got != prefix {
		t.Fatal("clipped a partial rune")
	}
	if got, clipped := textExcerpt([]byte(prefix + "!")); clipped || got != prefix+"!" {
		t.Fatal("clipped an exact fit")
	}
}
