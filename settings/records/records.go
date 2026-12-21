// Package records reads and atomically replaces private settings files.
// It has no dependency on connector credentials, discovery or transport.
package records

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
)

const Root = "/var/lib/waddleby/settings"

func Read[T any](dir, name string) (T, error) {
	var data T
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return data, nil
	}
	if err != nil {
		return data, err
	}
	err = json.Unmarshal(b, &data, json.RejectUnknownMembers(true))
	return data, err
}
func Save(dir, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".update-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.Write(b); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}
