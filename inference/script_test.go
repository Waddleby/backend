package inference

import (
	"encoding/json/v2"
	"strings"
)

// play answers scripted tool calls with the real handlers. The prompt and
// every result go to s.out, as the model would see them.
func (s *session) play(text, script string) error {
	params, err := s.threadParams(text)
	if err != nil {
		return err
	}
	if err := s.send(params); err != nil {
		return err
	}
	for line := range strings.Lines(script) {
		var f frame
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			return err
		}
		if err := s.propose(f); err != nil {
			return err
		}
	}
	return nil
}
