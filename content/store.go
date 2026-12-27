// Package content stores immutable owner files. SQL commits publish their
// references only after the file and its directory entry are durable.
package content

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
)

const Directory = "/var/lib/waddleby/content"

type Kind string

const (
	// Nothing writes these since migration 166. Collect needs the name to delete
	// the files that are left. Remove it in the release after that.
	Program    Kind = "programs"
	Transcript Kind = "calls"
	Identity   Kind = "identity"
	Memory     Kind = "memory"
	Skill      Kind = "skills"
	Document   Kind = "documents"
	Original   Kind = "attachments"
	Preview    Kind = "previews"
	Excerpt    Kind = "excerpts"
)

var formats = map[Kind]struct {
	ext   string
	limit int
}{
	Program: {".json", 256 << 10}, Transcript: {".json", 1 << 20}, Identity: {".md", 512}, Memory: {".md", 1024}, Skill: {".md", 8192}, Document: {".md", 1 << 20},
	Original: {".bin", 8 << 20}, Preview: {".jpg", 384 << 10}, Excerpt: {".txt", 32 << 10},
}

func (k Kind) Key(data []byte) string {
	return fmt.Sprintf("%s/%x%s", k, sha256.Sum256(data), formats[k].ext)
}

func (k Kind) valid(key string) bool {
	f, ok := formats[k]
	hash, okPrefix := strings.CutPrefix(key, string(k)+"/")
	hash, okSuffix := strings.CutSuffix(hash, f.ext)
	return ok && okPrefix && okSuffix && len(hash) == 64 && strings.Trim(hash, "0123456789abcdef") == ""
}

func (k Kind) Read(key string) ([]byte, error) {
	root, err := os.OpenRoot(Directory)
	if err != nil {
		return nil, err
	}
	defer closeRoot(root)
	return k.read(root, key)
}

func (k Kind) read(root *os.Root, key string) ([]byte, error) {
	if !k.valid(key) {
		return nil, errors.New("invalid owner file reference")
	}
	info, err := root.Lstat(key)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(formats[k].limit) {
		return nil, errors.New("invalid owner file")
	}
	f, err := root.Open(key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	// Read one extra byte so a file that grew after Lstat cannot pass as a valid prefix.
	b := make([]byte, info.Size()+1)
	n, err := io.ReadFull(f, b)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	b = b[:n]
	if int64(n) != info.Size() || k.Key(b) != key {
		return nil, fmt.Errorf("owner file failed integrity check: %s", key)
	}
	return b, nil
}

func (k Kind) Load(text *string) error {
	b, err := k.Read(*text)
	if err == nil {
		*text = string(b)
	}
	return err
}

// Keep collection out of the gap between publishing the file and committing
// its reference. Concurrent writers can safely publish the same bytes.
func (k Kind) Put(ctx context.Context, tx pgx.Tx, data []byte) (string, error) {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock_shared(811922)"); err != nil {
		return "", err
	}
	key, err := k.Publish(data)
	if err != nil {
		return "", err
	}
	// Reusing a digest between scans starts a fresh lifetime, even if its
	// new reference is withdrawn before the collector runs again.
	_, err = tx.Exec(ctx, "DELETE FROM assistant.content_orphans WHERE key=$1", key)
	return key, err
}

// Publish is also used by the migration while holding the exclusive lock.
func (k Kind) Publish(data []byte) (string, error) {
	root, err := os.OpenRoot(Directory)
	if err != nil {
		return "", err
	}
	defer closeRoot(root)
	return k.put(root, data)
}

func syncDir(root *os.Root, name string) error {
	d, err := root.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

func (k Kind) put(root *os.Root, data []byte) (string, error) {
	f, ok := formats[k]
	if !ok || len(data) > f.limit {
		return "", errors.New("invalid owner file size or type")
	}
	dir := string(k)
	if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if err := syncDir(root, "."); err != nil {
		return "", err
	}
	key := k.Key(data)
	// A previous publisher may have linked these bytes but not yet synced
	// the directory. Verify the contents and finish that sync before reuse.
	if err := k.verifyExisting(root, key, data); err == nil {
		return key, syncDir(root, dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	tmp := dir + "/.writing-" + rand.Text()
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0400)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, err = out.Write(data)
	if err == nil {
		err = out.Sync()
	}
	if e := out.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	if err = root.Link(tmp, key); errors.Is(err, fs.ErrExist) {
		// Another publisher won the race after our initial lookup.
		if err := k.verifyExisting(root, key, data); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	return key, syncDir(root, dir)
}

func (k Kind) verifyExisting(root *os.Root, key string, data []byte) error {
	existing, err := k.read(root, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(existing, data) {
		return errors.New("owner file conflict")
	}
	return nil
}

// Verify every live reference during upgrade and restore, including history.
func Verify(ctx context.Context, tx pgx.Tx) error {
	root, err := os.OpenRoot(Directory)
	if err != nil {
		return err
	}
	defer closeRoot(root)
	rows, err := tx.Query(ctx, "SELECT DISTINCT key FROM assistant.content_files")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return err
		}
		dir, _, _ := strings.Cut(key, "/")
		if _, err = Kind(dir).read(root, key); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Include rolled-back publications and interrupted temp files. The grace
// period lets short, earlier reader snapshots finish after a withdrawal.
func Collect(ctx context.Context, tx pgx.Tx) error {
	var locked bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(811922)").Scan(&locked); err != nil || !locked {
		return err
	}
	rows, err := tx.Query(ctx, "SELECT key FROM assistant.content_files")
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		live[key] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(Directory)
	if err != nil {
		return err
	}
	defer closeRoot(root)
	var candidates []string
	for k := range formats {
		dir := string(k)
		entries, err := fs.ReadDir(root.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			key := dir + "/" + e.Name()
			if live[key] || (!k.valid(key) && !strings.HasPrefix(e.Name(), ".writing-")) {
				continue
			}
			info, err := e.Info()
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				candidates = append(candidates, key)
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// File age says nothing about the last reader. Record the first missing
	// reference and require another scan under the publication lock.
	if _, err = tx.Exec(ctx, `INSERT INTO assistant.content_orphans(key)
 SELECT unnest($1::text[]) ON CONFLICT DO NOTHING`, candidates); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `DELETE FROM assistant.content_orphans
 WHERE key=ANY($1::text[]) AND observed_at <= clock_timestamp()-interval '5 minutes'
 RETURNING key`, candidates)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		if err := root.Remove(key); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ReadPart verifies a single transfer without rereading an entire attachment
// for each chunk. The client also checks the complete file digest.
func ReadPart(key string, offset, length int, want []byte) ([]byte, error) {
	if !Original.valid(key) || offset < 0 || length < 1 || length > 64<<10 || offset > formats[Original].limit-length {
		return nil, errors.New("invalid attachment part")
	}
	root, err := os.OpenRoot(Directory)
	if err != nil {
		return nil, err
	}
	defer closeRoot(root)
	f, err := root.Open(key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data := make([]byte, length)
	if _, err = f.ReadAt(data, int64(offset)); err != nil {
		return nil, err
	}
	actual := sha256.Sum256(data)
	if !bytes.Equal(actual[:], want) {
		return nil, errors.New("attachment part failed integrity check")
	}
	return data, nil
}

func closeRoot(root *os.Root) { _ = root.Close() }
