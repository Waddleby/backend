package content

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
)

func TestImmutableOwnerFiles(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeRoot(root)
	for _, kind := range []Kind{Identity, Memory, Document, Skill, Original, Preview, Excerpt} {
		t.Run(string(kind), func(t *testing.T) {
			body := []byte("First draft\n")
			key, err := kind.put(root, body)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := kind.put(root, body); err != nil || got != key {
				t.Fatal("retry", err)
			}
			if _, err := kind.put(root, []byte("uncommitted revision")); err != nil {
				t.Fatal(err)
			}
			if got, err := kind.read(root, key); err != nil || !bytes.Equal(got, body) {
				t.Fatal("lost published revision", err)
			}
			if err := root.Remove(key); err != nil {
				t.Fatal(err)
			}
			if _, err := kind.read(root, key); err == nil {
				t.Fatal("missing file returned content")
			}
			if err := root.WriteFile(key, []byte("tampered"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := kind.read(root, key); err == nil {
				t.Fatal("corrupt file accepted")
			}
			if _, err := kind.put(root, body); err == nil {
				t.Fatal("overwrote damaged file on retry")
			}
			if _, err := kind.read(root, "../"+key); err == nil {
				t.Fatal("unexpected path")
			}
			if _, err := kind.put(root, make([]byte, formats[kind].limit+1)); err == nil {
				t.Fatal("oversize file")
			}
		})
	}
}

func BenchmarkPublishDocument(b *testing.B) {
	for _, test := range []struct {
		name      string
		duplicate bool
	}{{"New", false}, {"Identical", true}} {
		b.Run(test.name, func(b *testing.B) {
			root, err := os.OpenRoot(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer closeRoot(root)
			body := bytes.Repeat([]byte("A document line\n"), 4096)
			if _, err := Document.put(root, body); err != nil {
				b.Fatal(err)
			}
			var revision uint64
			for b.Loop() {
				if !test.duplicate {
					revision++
					binary.LittleEndian.PutUint64(body, revision)
				}
				if _, err := Document.put(root, body); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
