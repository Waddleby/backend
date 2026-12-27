package chat

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"encoding/xml"
	"errors"
	"image/jpeg"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

const partSize = 64 << 10
const fileLimit = 8 << 20
const excerptLimit = 32 << 10

// Every picture reaches the model as its own preview. Six of the largest
// previews still fit in one request to the agent.
const imageLimit = 6

type FileSpec struct {
	Recognized string `json:"recognized,omitempty"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Size       int    `json:"size"`
	Digest     string `json:"digest"`
	Clipped    bool   `json:"clipped,omitempty"`
}

type ChatFile struct {
	ThumbnailSize int `json:"thumbnailSize,omitzero"`
	FileSpec
	ID    string `json:"id"`
	Topic string `json:"topicId"`
	Task  string `json:"taskId,omitempty"`
	Rev   int64  `json:"rev"`
}

// ChatImage is a further picture of a message. The first file uses the ID of
// the message, so each of these needs one of its own.
type ChatImage struct {
	ID string `json:"id"`
	FileSpec
}

const fileInfo = `jsonb_strip_nulls(jsonb_build_object('id',f.id,'topicId',f.topic_id,'name',f.name,'kind',f.kind,
 'thumbnailSize',CASE WHEN f.kind='image' THEN f.preview_size END,'size',f.original_size,'digest',f.digest,'clipped',f.clipped,'taskId',f.task_id,'rev',f.revision))`
const visibleFiles = `(SELECT jsonb_agg(` + fileInfo + ` ORDER BY f.created_at DESC,f.message_id,f.position)
 FROM chat_files f JOIN messages m ON m.id=f.message_id WHERE m.erased_at IS NULL AND (f.task_id IS NOT NULL
 OR f.id IN (SELECT id FROM chat_files ORDER BY created_at DESC,message_id,position LIMIT 100)))`

type FilePart struct {
	Thumbnail bool   `json:"thumbnail,omitempty"`
	ID        string `json:"id"`
	ChatID    string `json:"chatId"`
	Topic     string `json:"topicId"`
	Part      int    `json:"part"`
	Preview   bool   `json:"preview,omitempty"`
	Data      []byte `json:"data,omitempty"`
}

// Both transports use the same part numbers, including after a lost reply.
// A duplicate can only repeat the exact bytes under the original identity.
func (s *Store) FilePart(ctx context.Context, data []byte, upload bool) (Page, error) {
	var q FilePart
	if json.Unmarshal(data, &q, json.RejectUnknownMembers(true)) != nil || !ValidID(q.ChatID) || !ValidID(q.ID) || !ValidID(q.Topic) ||
		q.Part < 0 || q.Part >= fileLimit/partSize || q.Preview && q.Part >= 6 || len(q.Data) > partSize || upload != (len(q.Data) > 0) || !upload && q.Preview || q.Thumbnail && (upload || q.Part >= 6) {
		return Page{}, ErrWorkInvalid
	}
	p := Page{ChatID: q.ChatID, Mode: ProtocolMode, Messages: []Message{}}
	if !upload {
		var key string
		var hash []byte
		var size int
		err := s.db.QueryRow(ctx, `SELECT CASE WHEN $4 THEN f.preview_key ELSE 'attachments/'||f.digest||'.bin' END, f.part_hashes[$5::int+1],f.original_size
  FROM chat_files f JOIN messages m ON m.id=f.message_id
  WHERE f.id=$1 AND f.topic_id=$2 AND (NOT $4 OR f.kind='image') AND m.erased_at IS NULL AND EXISTS(SELECT FROM topics WHERE id=$3 AND is_chat)`,
			q.ID, q.Topic, q.ChatID, q.Thumbnail, q.Part).Scan(&key, &hash, &size)
		if err == nil {
			start := q.Part * partSize
			if q.Thumbnail {
				preview, e := content.Preview.Read(key)
				if e != nil {
					return Page{}, e
				}
				if start < len(preview) {
					q.Data = preview[start:min(len(preview), start+partSize)]
				}
			} else if start < size {
				q.Data, err = content.ReadPart(key, start, min(size-start, partSize), hash)
			}
		}
		if errors.Is(err, pgx.ErrNoRows) || err == nil && len(q.Data) == 0 {
			return Page{}, ErrWorkChanged
		}
		p.Part = &q
		return p, err
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Serialize promotion and retries for this upload only, never for a
		// whole file transfer. Uploads don't advance the conversation clock.
		if err := fileLock(ctx, tx, q.ID); err != nil {
			return err
		}
		var current, exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat),EXISTS(SELECT FROM chat_files WHERE id=$2 AND topic_id=$3)`, q.ChatID, q.ID, q.Topic).Scan(&current, &exists); err != nil {
			return err
		}
		if !current {
			return ErrChanged
		}
		if exists {
			return nil
		}
		if err := activeTopic(ctx, tx, q.Topic); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO chat_file_parts(id,topic_id,preview,part,payload) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, q.ID, q.Topic, q.Preview, q.Part, q.Data)
		if err != nil || tag.RowsAffected() == 1 {
			return err
		}
		var same bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM chat_file_parts WHERE id=$1 AND topic_id=$2 AND preview=$3 AND part=$4 AND payload=$5)`, q.ID, q.Topic, q.Preview, q.Part, q.Data).Scan(&same); err != nil {
			return err
		}
		if !same {
			return ErrConflict
		}
		return nil
	})
	q.Data = nil
	p.Part = &q
	return p, err
}

func fileLock(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,42))", id)
	return err
}

// validFiles checks how files are combined. Preparing them checks each one.
func (c Command) validFiles() bool {
	if len(c.MoreImages) == 0 {
		return true
	}
	if c.File == nil || c.File.Kind != "image" || c.VoiceRequest || len(c.MoreImages) >= imageLimit {
		return false
	}
	seen := map[string]bool{c.CommandID: true}
	for _, f := range c.MoreImages {
		if !ValidID(f.ID) || seen[f.ID] || f.Kind != "image" {
			return false
		}
		seen[f.ID] = true
	}
	return true
}

// files lists what the message will carry, in the order the owner chose.
func (c Command) files(topic string) []preparedFile {
	if c.File == nil {
		return nil
	}
	out := []preparedFile{{FileSpec: *c.File, ID: c.CommandID, Topic: topic, Rev: 1}}
	for _, f := range c.MoreImages {
		out = append(out, preparedFile{FileSpec: f.FileSpec, ID: f.ID, Topic: topic, Rev: 1})
	}
	return out
}

// sameFiles compares a repeated command with the message it created.
func (c Command) sameFiles(m Message) bool {
	same := func(sent FileSpec, saved ChatFile) bool {
		return sent.Name == saved.Name && sent.Digest == saved.Digest && sent.Kind == saved.Kind && sent.Size == saved.Size
	}
	if (c.File == nil) != (m.File == nil) || c.File != nil && !same(*c.File, *m.File) {
		return false
	}
	return slices.EqualFunc(c.MoreImages, m.MoreImages, func(sent ChatImage, saved ChatFile) bool {
		return sent.ID == saved.ID && same(sent.FileSpec, saved)
	})
}

func (f FileSpec) valid() bool {
	if !agenttools.Text(f.Name, 180) || strings.TrimSpace(f.Name) != f.Name || strings.HasPrefix(f.Name, ".") || strings.ContainsAny(f.Name, "/\\:\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069") ||
		f.Size < 1 || f.Size > fileLimit || len(f.Digest) != 64 {
		return false
	}
	if f.Kind == "meeting" {
		return strings.HasSuffix(f.Name, ".txt") && f.Size <= turn.MeetingLimit && !f.Clipped
	}
	switch strings.ToLower(path.Ext(f.Name)) {
	case ".pdf":
		return f.Kind == "pdf"
	case ".txt", ".md", ".csv", ".json", ".log", ".markdown", ".tsv", ".ics", ".eml", ".xml":
		return f.Kind == "text"
	case ".docx":
		return f.Kind == "docx"
	case ".jpg", ".jpeg", ".png", ".heic", ".heif", ".webp", ".gif", ".tiff", ".tif":
		return f.Kind == "image"
	}
	return false
}

type preparedFile struct {
	ChatFile
	excerptKey, previewKey string
	previewSize            int
	hashes                 [][]byte
}

func (f *preparedFile) prepare(ctx context.Context, tx pgx.Tx) error {
	if !f.valid() || f.Recognized != "" && (f.Kind != "image" || len(f.Recognized) > 8192 || strings.ContainsAny(f.Recognized, "\x00\f")) {
		return ErrWorkInvalid
	}
	var original, preview []byte
	var count, aux int
	if err := tx.QueryRow(ctx, `SELECT string_agg(payload,''::bytea ORDER BY part) FILTER(WHERE NOT preview),
 string_agg(payload,''::bytea ORDER BY part) FILTER(WHERE preview),
 coalesce(max(part) FILTER(WHERE NOT preview)+1,0),coalesce(max(part) FILTER(WHERE preview)+1,0)
 FROM chat_file_parts WHERE id=$1 AND topic_id=$2`, f.ID, f.Topic).Scan(&original, &preview, &count, &aux); err != nil {
		return err
	}
	sum := sha256.Sum256(original)
	if len(original) != f.Size || hex.EncodeToString(sum[:]) != f.Digest || count != (len(original)+partSize-1)/partSize || aux != (len(preview)+partSize-1)/partSize {
		return ErrConflict
	}
	var excerpt string
	var image []byte
	switch f.Kind {
	case "image":
		if !imageHeader(original) || !validPreview(preview) {
			return ErrWorkInvalid
		}
		image = preview
		f.ThumbnailSize = len(image)
		excerpt, f.Recognized = f.Recognized, ""
	case "pdf":
		if !bytes.HasPrefix(original, []byte("%PDF-")) {
			return ErrWorkInvalid
		}
		if validPreview(preview) {
			image = preview
		} else if len(preview) == 0 || len(preview) > excerptLimit || !utf8.Valid(preview) || bytes.IndexByte(preview, 0) >= 0 {
			return ErrWorkInvalid
		} else {
			excerpt = string(preview)
		}
	case "text", "meeting":
		if len(preview) != 0 || !utf8.Valid(original) || bytes.IndexByte(original, 0) >= 0 {
			return ErrWorkInvalid
		}
		if f.Kind == "text" {
			var clipped bool
			excerpt, clipped = textExcerpt(original)
			f.Clipped = f.Clipped || clipped
		} else {
			excerpt = string(original)
		}
		if f.Kind == "meeting" && (strings.Count(excerpt, "\n") > 12000 || !agenttools.Text(strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(excerpt), turn.MeetingLimit)) {
			return ErrWorkInvalid
		}
	case "docx":
		if len(preview) != 0 {
			return ErrWorkInvalid
		}
		var err error
		if excerpt, err = docxText(original); err != nil {
			return err
		}
	}
	if f.Kind != "meeting" && len(excerpt) > excerptLimit {
		excerpt = excerpt[:excerptLimit]
		for !utf8.ValidString(excerpt) {
			excerpt = excerpt[:len(excerpt)-1]
		}
		f.Clipped = true
	}
	if len(image) == 0 && strings.TrimSpace(excerpt) == "" {
		return ErrWorkInvalid
	}
	originalKey, err := content.Original.Put(ctx, tx, original)
	if err != nil {
		return err
	}
	// A reviewed transcript is already the exact UTF-8 input. Keep a single copy.
	excerptKey := originalKey
	if f.Kind != "meeting" {
		excerptKey, err = content.Excerpt.Put(ctx, tx, []byte(excerpt))
		if err != nil {
			return err
		}
	}
	var previewKey string
	if len(image) > 0 {
		previewKey, err = content.Preview.Put(ctx, tx, image)
		if err != nil {
			return err
		}
	}
	hashes := make([][]byte, 0, count)
	for offset := 0; offset < len(original); offset += partSize {
		h := sha256.Sum256(original[offset:min(offset+partSize, len(original))])
		hashes = append(hashes, h[:])
	}
	f.excerptKey, f.previewKey, f.previewSize, f.hashes = excerptKey, previewKey, len(image), hashes
	return nil
}

func (f *preparedFile) publish(ctx context.Context, tx pgx.Tx, message string, position int) error {
	_, err := tx.Exec(ctx, `INSERT INTO chat_files(message_id,position,id,topic_id,name,kind,digest,original_size,excerpt_key,preview_key,preview_size,clipped,part_hashes)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,nullif($10,''),nullif($11,0),$12,$13)`, message, position, f.ID, f.Topic, f.Name, f.Kind, f.Digest, f.Size, f.excerptKey, f.previewKey, f.previewSize, f.Clipped, f.hashes)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "DELETE FROM chat_file_parts WHERE id=$1", f.ID)
	return err
}

// The upload has already passed full UTF-8 validation. Copy only the
// excerpt so a short preview cannot retain the entire upload.
func textExcerpt(data []byte) (string, bool) {
	if len(data) <= excerptLimit {
		return string(data), false
	}
	end := excerptLimit
	for !utf8.RuneStart(data[end]) {
		end--
	}
	return string(data[:end]), true
}

func imageHeader(b []byte) bool {
	return bytes.HasPrefix(b, []byte("\xff\xd8\xff")) || bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) ||
		bytes.HasPrefix(b, []byte("GIF8")) || bytes.HasPrefix(b, []byte("II*\x00")) || bytes.HasPrefix(b, []byte("MM\x00*")) ||
		len(b) >= 12 && (string(b[4:8]) == "ftyp" || string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP")
}
func validPreview(data []byte) bool {
	c, err := jpeg.DecodeConfig(bytes.NewReader(data))
	return err == nil && c.Width > 0 && c.Height > 0 && c.Width <= 2048 && c.Height <= 2048
}

// Extract only document text. No macros, remote relationships or nested
// files are opened. Bound both decompression and the resulting excerpt.
func docxText(data []byte) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", ErrWorkInvalid
	}
	for _, f := range z.File {
		if f.Name != "word/document.xml" {
			continue
		}
		if f.UncompressedSize64 > 16<<20 {
			return "", ErrWorkInvalid
		}
		r, err := f.Open()
		if err != nil {
			return "", ErrWorkInvalid
		}
		defer func() { _ = r.Close() }()
		dec := xml.NewDecoder(io.LimitReader(r, (16<<20)+1))
		var text strings.Builder
		for text.Len() <= excerptLimit {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", ErrWorkInvalid
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "t" {
					var line string
					if err := dec.DecodeElement(&line, &t); err != nil {
						return "", ErrWorkInvalid
					}
					text.WriteString(line)
				}
			case xml.EndElement:
				if t.Name.Local == "p" {
					text.WriteByte('\n')
				}
			}
		}
		return text.String(), nil
	}
	return "", ErrWorkInvalid
}

func (c WorkChange) linkFile(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || !ValidID(c.Target) || c.Rev <= 0 || c.Status != "" && !ValidID(c.Status) || c.At != "" || c.Title != "" || c.Answer != "" || c.Cooldown != "" {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_files f SET task_id=nullif($3,'')::uuid,revision=revision+1
 WHERE id=$1 AND revision=$2 AND f.kind<>'meeting' AND EXISTS(SELECT FROM topics WHERE id=f.topic_id AND state='active')
 AND NOT EXISTS(SELECT FROM chat_entries WHERE message_id=f.message_id AND private_input)
 AND NOT EXISTS(SELECT FROM chat_tasks WHERE id=f.task_id AND state IN ('queued','running','waiting'))
 AND ($3='' OR EXISTS(SELECT FROM chat_tasks WHERE id=nullif($3,'')::uuid AND topic_id=f.topic_id AND state IN ('open','failed')))`, c.Target, c.Rev, c.Status)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	return err
}

// sourceDigest identifies everything a message carries. A single file keeps the
// digest of its bytes.
const sourceDigest = `(SELECT CASE WHEN count(*)=1 THEN min(x.digest)
 ELSE encode(sha256(convert_to(string_agg(x.digest,'' ORDER BY x.position),'UTF8')),'hex') END FROM chat_files x WHERE x.message_id=f.message_id)`

func (j *Job) loadFile(ctx context.Context, tx pgx.Tx) error {
	type row struct {
		turn.Attachment
		preview *string
	}
	rows, err := tx.Query(ctx, `SELECT f.name,f.excerpt_key,f.preview_key,f.clipped,f.kind='meeting',
 EXISTS(SELECT FROM project_records pr JOIN messages src ON src.id=pr.source_id
 WHERE pr.file_digest=`+sourceDigest+` AND (pr.topic_id=$1 OR src.topic_id=$1) AND src.erased_at IS NULL
 AND pr.source_id<>f.message_id AND pr.status NOT IN ('dismissed','undone'))
 FROM chat_files f JOIN messages m ON m.id=f.message_id
 WHERE f.topic_id=$1 AND m.erased_at IS NULL AND (f.message_id=$2 OR f.task_id=nullif($3,'')::uuid)
 ORDER BY f.message_id,f.position`, j.topic, j.id, j.task)
	if err != nil {
		return err
	}
	files, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (f row, err error) {
		err = r.Scan(&f.Name, &f.Text, &f.preview, &f.Clipped, &f.Meeting, &f.Indexed)
		return f, err
	})
	if err != nil {
		return err
	}
	for _, f := range files {
		kind := content.Excerpt
		if f.Meeting {
			kind = content.Original
			f.Indexed = false
		}
		if err := kind.Load(&f.Text); err != nil {
			return err
		}
		if f.preview != nil {
			if f.JPEG, err = content.Preview.Read(*f.preview); err != nil {
				return err
			}
		}
		if currentOnly(j.owner) {
			f.Indexed = false
		}
		if j.file == nil {
			j.file = &f.Attachment
		} else {
			f.Indexed = false
			j.file.More = append(j.file.More, f.Attachment)
		}
	}
	return nil
}
