package content

import (
	"bytes"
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
