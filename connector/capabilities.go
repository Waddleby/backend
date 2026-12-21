package connector

import (
	_ "embed"
	"encoding/json/v2"
	"sync"

	"waddleby.local/waddleby/agenttools"
)

//go:embed capabilities.json
var manifestData []byte

type Manifest struct {
	Name   string            `json:"name"`
	Reads  string            `json:"reads"`
	Writes map[string]string `json:"writes"`
}

var manifests = sync.OnceValue(func() map[string]Manifest {
	var m map[string]Manifest
	if err := json.Unmarshal(manifestData, &m, json.RejectUnknownMembers(true)); err != nil {
		return nil
	}
	return m
})

// A manifest limits what an adapter can advertise. It can never enable
// an operation or change the mandatory one-use confirmation policy.
func Capability(id string) Manifest      { return manifests()[agenttools.Provider(id)] }
func Supports(id, operation string) bool { return Capability(id).Writes[operation] != "" }
