package chat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"image"
	"image/jpeg"

	"waddleby.local/waddleby/agenttools"
)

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
	checkSeveralImages(f)
}

// One message with several pictures is one turn. Each picture keeps its own
// bytes, order and text through storage, a retry and the handoff.
func checkSeveralImages(f workspaceFixture) {
	t, ctx, s := f.t, f.ctx, f.store
	var previews [][]byte
	var specs []ChatImage
	for i, text := range []string{"Museum pass\nTotal CHF 24", "Harbour Hotel\nReference HB-7731\nTotal CHF 410", ""} {
		var img bytes.Buffer
		if err := jpeg.Encode(&img, image.NewGray(image.Rect(0, 0, 20+i, 10)), nil); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(img.Bytes())
		previews = append(previews, img.Bytes())
		specs = append(specs, ChatImage{ID: newID(), Name: "Photo.jpg", Kind: "image", Size: img.Len(), Digest: hex.EncodeToString(sum[:]), Recognized: text})
	}
	stage := func(i int) {
		t.Helper()
		for _, preview := range []bool{false, true} {
			data, _ := json.Marshal(FilePart{ID: specs[i].ID, ChatID: f.chat, Topic: f.chat, Preview: preview, Data: previews[i]})
			if _, err := s.FilePart(ctx, data, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	cmd := Command{CommandID: specs[0].ID, Body: "File the hotel booking", File: &specs[0].FileSpec, MoreImages: specs[1:]}
	stage(0)
	stage(1)
	if _, err := s.Send(ctx, cmd, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("sent without the last picture", err)
	}
	stage(2)
	for range 2 {
		page, err := s.Send(ctx, cmd, "")
		if err != nil || page.Messages[0].File.ID != cmd.CommandID || len(page.Messages[0].MoreImages) != 2 ||
			page.Messages[0].MoreImages[0].ID != specs[1].ID || page.Messages[0].MoreImages[1].ID != specs[2].ID {
			t.Fatal("lost a picture or its order", err)
		}
	}
	j, err := s.claim(ctx)
	if err != nil || j == nil || j.file == nil || len(j.file.More) != 2 {
		t.Fatal("handoff lost a picture", err)
	}
	for i, v := range j.file.All() {
		if !bytes.Equal(v.JPEG, previews[i]) || v.Text != specs[i].Recognized {
			t.Fatal("handoff changed a picture", i)
		}
	}
	f.complete(j, "I filed the booking.")
}
