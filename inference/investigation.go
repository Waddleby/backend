package inference

import (
	"encoding/json/v2"
	"strings"

	"waddleby.local/waddleby/turn"
)

func (s *session) dynamicTools() bool {
	return s.invoke != nil || s.tools || s.recall != nil || s.stage == turn.Investigate && s.evidence != nil
}

func evidenceTools() []object {
	return []object{{
		"type": "namespace", "name": "waddleby", "description": "Read current evidence for this assessment.",
		"tools": []object{{
			"type": "function", "name": "search_evidence", "deferLoading": false,
			"description": "Search one listed local snapshot by ID or words in short summaries, e.g. calendar, vendor name or issue title. All words must match. Start at offset 0. Use next for further results. Cite the returned citation, never the resource ID.",
			"inputSchema": object{"type": "object", "additionalProperties": false, "required": []string{"source", "query", "offset"}, "properties": object{
				"source": object{"type": "string", "minLength": 1, "maxLength": 64, "description": "An exact entry from the supplied sources list"},
				"query":  object{"type": "string", "minLength": 1, "maxLength": 160},
				"offset": object{"type": "integer", "minimum": 0},
			}},
		}},
	}}
}

func (s *session) searchEvidence(f frame, tool string, args []byte) error {
	var q turn.SnapshotQuery
	if tool != "search_evidence" || s.evidence == nil || json.Unmarshal(args, &q, json.RejectUnknownMembers(true)) != nil ||
		q.Source == "" || q.Offset < 0 || len(q.Query) > 160 || strings.TrimSpace(q.Query) == "" {
		return s.toolResult(f, false, "Only targeted search_evidence reads are available.")
	}
	page, err := s.evidence(q)
	if err != nil {
		return s.toolResult(f, false, "Source unavailable. Do not infer absence.")
	}
	s.metrics.Reads++
	data, err := json.Marshal(page)
	if err != nil {
		return err
	}
	return s.toolResult(f, true, string(data))
}
