// Package contracts embeds reviewed protocol inputs shared by Waddleby and the fixture peer.
package contracts

import (
	_ "embed"
	"encoding/json/v2"
	"sync"
)

//go:embed assessment.schema.json
var AssessmentSchema string

//go:embed tools.json
var Tools string

// Version is set by release builds and shared by every client handshake.
var Version = "dev"

//go:embed codex.lock.json
var codexLock []byte

// CodexVersion is the runtime whose protocol the contract tests verify.
var CodexVersion = sync.OnceValue(func() string {
	var lock struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(codexLock, &lock); err != nil || lock.Version == "" {
		panic("invalid embedded Codex lock")
	}
	return lock.Version
})
