// Package triage scores routine connector evidence. The worker decides how sure an answer must be to suppress an event.
package triage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

const BatchLimit = 24

// Timeout covers one batch with all retries. A model on a small server needs
// longer than a hosted one, and critical events never wait for it.
const Timeout = 20 * time.Second
const DefaultDecisionModel = "gpt-6-luna"

// DefaultConfidence is how likely an event must be to need no attention before
// a suppressing answer takes effect.
const DefaultConfidence = 0.99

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

// Answer keeps the score of an unsure choice, so the worker can apply its own
// limit and record what a different one would have done. Confidence is the
// probability of the chosen side, quiet or not. The provider's own confidence
// is about a single choice, so an event split between ignore and digest looks
// unsure although both keep it quiet. A chat model reports none. An empty
// choice means there was no usable answer.
type Answer struct {
	Choice     string   `json:"choice"`
	Confidence *float64 `json:"confidence,omitempty"`
}

// Sure reports whether the answer may suppress an event.
func (a Answer) Sure(limit float64) bool { return a.Confidence == nil || *a.Confidence >= limit }

// Result has zero tokens if the provider did not report its usage. The rest
// says what those tokens were, so the usage report can price them.
type Result struct {
	Answers map[string]Answer `json:"answers"`
	Tokens  int               `json:"tokens"`
	Model   string            `json:"model,omitempty"`
	Cached  int               `json:"cached,omitzero"`
	Output  int               `json:"output,omitzero"`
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
func decisionError(err error, fallback Problem) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return fallback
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
			return Result{}, refused(resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		if err != nil {
			return Result{}, decisionError(err, "invalid decision response")
		}
		out, err := decode(data)
		out.Model = model
		return out, err
	}
}

func quiet(choice string) bool {
	return choice == "ignore" || choice == "remember" || choice == "digest"
}

func known(choice string) bool { return quiet(choice) || choice == "wake" || choice == "urgent" }

func decode(raw []byte) (Result, error) {
	var response struct {
		Answers []struct {
			Name          string `json:"name"`
			Type          string `json:"type"`
			Choice        string `json:"choice"`
			Probabilities []struct {
				Value       string  `json:"value"`
				Probability float64 `json:"probability"`
			} `json:"probabilities"`
		} `json:"answers"`
		Usage struct {
			Tokens  int `json:"input_tokens"`
			Details struct {
				Cached int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Usage.Tokens <= 0 {
		return Result{}, errors.New("missing decision usage")
	}
	out := Result{Answers: map[string]Answer{}, Tokens: response.Usage.Tokens, Cached: response.Usage.Details.Cached}
	for _, a := range response.Answers {
		_, duplicate := out.Answers[a.Name]
		out.Answers[a.Name] = Answer{}
		if duplicate || a.Type != "choice" || !known(a.Choice) {
			continue
		}
		// A hosted answer without a score counts as unsure, never as unscored.
		var side float64
		valid := true
		for _, p := range a.Probabilities {
			valid = valid && p.Probability >= 0 && p.Probability <= 1
			if known(p.Value) && quiet(p.Value) == quiet(a.Choice) {
				side += p.Probability
			}
		}
		if valid {
			// Rounded parts can add up to slightly more or less than they should.
			out.Answers[a.Name] = Answer{a.Choice, new(min(1, math.Round(side*1e4)/1e4))}
		}
	}
	return out, nil
}
