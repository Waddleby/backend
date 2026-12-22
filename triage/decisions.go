// Package triage scores routine connector evidence. Low-confidence suppression votes fall back to agent review.
package triage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const BatchLimit = 24
const DefaultDecisionModel = "gpt-6-luna"

type Item struct {
	Source     string `json:"source"`
	Resource   string `json:"resource,omitempty"`
	Text       string `json:"text"`
	Previous   string `json:"previous,omitempty"`
	Preference string `json:"preference,omitempty"`
	Rule       string `json:"rule,omitempty"`
}
type Batch struct {
	Time   string   `json:"time"`
	Quiet  bool     `json:"quiet"`
	Topics []string `json:"topics,omitempty"`
	Items  []Item   `json:"items"`
}
type Result struct {
	Votes  map[string]string `json:"votes"`
	Tokens int               `json:"tokens"`
}
type Decide func(context.Context, Batch) (Result, error)

func Name(i int) string { return fmt.Sprintf("event_%d", i) }

// Reserve conservatively before submission, including request framing. A
// lost reply keeps its reservation so retries cannot spend twice.
func Reserve(b Batch) (int, error) {
	// Leave room for any configured model identifier, regardless of the
	// name in the independently deployed scoring sidecar.
	raw, err := decisionBody(b, strings.Repeat("a", 64), DefaultDecisionModel)
	return len(raw) + 128 - len(DefaultDecisionModel) + 512 + 128*len(b.Items), err
}

// Retain cancellation and timeout for the scorer without exposing endpoint details.
func decisionError(err error, fallback string) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return errors.New(fallback)
	}
}

func OpenAI(key, model string) Decide {
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte("waddleby/decisions/v1:"+key)))
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, b Batch) (Result, error) {
		raw, err := decisionBody(b, scope, model)
		if err != nil {
			return Result{}, err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", "https://api.openai.com/v1/decisions", bytes.NewReader(raw))
		if err != nil {
			return Result{}, err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return Result{}, decisionError(err, "decisions unavailable")
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return Result{}, errors.New("decisions request declined")
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		if err != nil {
			return Result{}, decisionError(err, "invalid decision response")
		}
		return decode(data)
	}
}

func decode(raw []byte) (Result, error) {
	var response struct {
		Answers []struct {
			Name       string  `json:"name"`
			Type       string  `json:"type"`
			Choice     string  `json:"choice"`
			Confidence float64 `json:"confidence"`
		} `json:"answers"`
		Usage struct {
			Tokens int `json:"input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Usage.Tokens <= 0 {
		return Result{}, errors.New("missing decision usage")
	}
	out := Result{Votes: map[string]string{}, Tokens: response.Usage.Tokens}
	for _, a := range response.Answers {
		_, duplicate := out.Votes[a.Name]
		out.Votes[a.Name] = ""
		if duplicate || a.Type != "choice" || a.Confidence < 0 || a.Confidence > 1 {
			continue
		}
		switch a.Choice {
		case "ignore", "remember", "digest":
			if a.Confidence >= 0.99 {
				out.Votes[a.Name] = a.Choice
			}
		case "wake", "urgent", "brief", "attention":
			out.Votes[a.Name] = a.Choice
		}
	}
	return out, nil
}
