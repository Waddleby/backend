package agenttools

import (
	"regexp"
	"slices"
	"strings"
)

var responsibilities = []string{"lead", "contribute", "follow"}

func ValidContext(area, role string) bool {
	return AreaName(area) && (role == "" || slices.Contains(responsibilities, role))
}

// Only a suggestion can draw on an earlier statement. An explicit correction
// must cite the current owner input. Never treat model output as evidence.
func (p Proposal) ContextEvidence(owner string, prior []string) bool {
	if p.Tool != "set_topic_context" || strings.TrimSpace(p.Detail) == "" {
		return false
	}
	if strings.Contains(owner, p.Detail) {
		return true
	}
	return p.State == "suggest" && slices.ContainsFunc(prior, func(text string) bool { return strings.Contains(text, p.Detail) })
}

// This conservative allowlist is used only for automatic activation and
// eligible archived notes. It never decides which conversations Dreamer sees.
var durablePreference = regexp.MustCompile(`(?i)^(?:i (?:always |usually |generally |normally )?(?:prefer |like |avoid |use |travel |choose |work best )|my (?:preferred|usual|default) |ich (?:bevorzuge|reise (?:gern|immer)|mag|vermeide) |meine? (?:übliche|bevorzugte) )`)

// A time qualifier or exception may still be part of a preference worth
// reviewing. Sensitive or operational content must stay out of both paths.
const operationalTerms = `approv[a-z]*|authori[a-z]*|permissions?|consent|send[a-z]*|sign[a-z]*|pay[a-z]*|delete|access|allow|grant`
const sensitiveTerms = `credentials?|passwords?|tokens?|key|address|diagnos[a-z]*|health|medical|medicat[a-z]*|religio[a-z]*|politic[a-z]*|sex[a-z]*|income|salary|bank[a-z]*|budget|family|husband|wife|children|kids|ignore|forget|remember|unlock|alarm|emergency|therapy|medicine|prescription|disease|allerg[a-z]*|immigration|disab[a-z]*|pregnan[a-z]*|confidential|secret|private|personal|passwort|krank[a-z]*|gesund[a-z]*|kirche|kinder|immer senden|erlaub[a-z]*|genehmig[a-z]*`

const protectedTerms = operationalTerms + `|book|purchase|tell|` + sensitiveTerms

var protectedPreference = regexp.MustCompile(`(?i)[@"“”]|\b(?:` + protectedTerms + `)\b`)
var transientPreference = regexp.MustCompile(`(?i)[0-9@;:\n"“”/]|\b(?:for (this|now|my|the)|today|next|tonight|yesterday|this|temporary|only|trip to|one.off|meeting with|heute|nur|dies[a-z]*|never|do not|except|` + protectedTerms + `)\b`)
var temporaryExcerpt = regexp.MustCompile(`(?i)[0-9;:\n/!?]|\b(?:for (this|now)|today|next|tonight|yesterday|this|temporary|trip to|one.off|meeting with|heute|dies[a-z]*)\b`)

// A cost already included in a comparison isn't a request to pay. Only
// exclude the cost construction from the risk scan, never its object or
// any other instruction. The original text remains the evidence and note.
var includedCost = regexp.MustCompile(`(?i)\b(after|before) paying for\b`)

var profileSections = []string{"identity", "communication", "about", "core", "conventions"}
var memorySubjects = []string{"general", "travel", "lodging", "home", "work", "agenda"}

// Subject labels are model decisions. They carry no action permissions.
func MemorySubject(section string) bool { return slices.Contains(memorySubjects, section) }

func StandingPreference(s string) bool {
	return len(s) <= 300 && durablePreference.MatchString(s) && !transientPreference.MatchString(includedCost.ReplaceAllString(s, " ")) && !strings.ContainsAny(s, "!?")
}

// Only a complete standing preference may become active across topics.
// An exact excerpt of a mixed reply can be offered for review, never used
// automatically. Reject partial words and truncated qualifications.
func (p Proposal) GlobalMemorySection(owner string) (string, bool) {
	if p.Tool != "save_memory" || p.Scope != "global" || p.Area != "" || strings.TrimSpace(p.Detail) == "" {
		return "", false
	}
	if p.Section == "about" {
		return "about", len(p.Detail) <= 160 && !transientPreference.MatchString(p.Detail) && strings.Contains(owner, p.Detail)
	}
	section := p.Section
	if MemorySubject(section) {
		if strings.TrimSpace(owner) == p.Detail && StandingPreference(p.Detail) {
			return section, true
		}
		// Other phrasing and excerpts are offered for review only.
		section = "core"
	}
	if !ProfileSection(section) || len(p.Detail) > 300 || temporaryExcerpt.MatchString(p.Detail) || protectedPreference.MatchString(owner) {
		return "", false
	}
	before, after, found := strings.Cut(owner, p.Detail)
	if !found || strings.TrimSpace(p.Detail) != p.Detail {
		return "", false
	}
	before, after = strings.TrimSpace(before), strings.TrimSpace(after)
	start := before == "" || strings.HasSuffix(before, ",") || strings.HasSuffix(before, ".") || strings.HasSuffix(before, ";")
	end := after == "" || strings.HasSuffix(p.Detail, ".") || strings.HasPrefix(after, ".")
	return section, start && end
}

// Dreamer can suggest a lesson about a purchase or a book for owner
// review. The automatic-activation policy remains more restrictive.
var protectedLesson = regexp.MustCompile(`(?i)[@"“”]|\b(?:` + operationalTerms + `|` + sensitiveTerms + `)\b`)

func ReviewablePreference(s string) bool {
	return !protectedLesson.MatchString(includedCost.ReplaceAllString(s, " ")) && !strings.ContainsRune(s, 0)
}

// Profile sections are text only. They do not grant tools or change policy.
func ProfileSection(section string) bool {
	return slices.Contains(profileSections, section)
}

// Style examples describe how to respond. A sample is never evidence for
// a fact, permission or verbatim instruction. Let the model infer the moves,
// but only commit the corresponding bounded, editable writing guidance.
var replyMoves = map[string]string{
	"change":      "Lead with what changed.",
	"impact":      "Explain the impact.",
	"action":      "Suggest a concrete next step.",
	"options":     "Offer practical alternatives.",
	"tradeoffs":   "Compare the trade-offs.",
	"reason":      "Explain the reasoning.",
	"question":    "Ask a focused follow-up.",
	"recommend":   "Give a clear recommendation.",
	"brief":       "Keep it concise.",
	"warm":        "Use a warm tone.",
	"direct":      "Be direct.",
	"empathy":     "Acknowledge how I feel.",
	"uncertainty": "Flag uncertainty.",
	"evidence":    "Cite supporting evidence.",
	"example":     "Give a concrete example.",
	"steps":       "Use step-by-step instructions.",
}

func (p Proposal) SetupDetail(owner string, hasExample bool, previous []Proposal) (string, bool) {
	if p.Tool == "set_attention" && p.Attention != nil {
		a := p.Attention
		if !a.Valid() || (a.Mode != "personal" && a.Mode != "work" && a.Mode != "work_briefs") || !strings.Contains(owner, p.Detail) || !strings.Contains(strings.ToLower(p.Detail), a.Area) || a.Digest != "" {
			return "", false
		}
		for _, q := range previous {
			if q.Attention != nil && q.Attention.Area == a.Area {
				return "", false
			}
			if q.Tool == "save_memory" && (strings.Contains(p.Detail, q.Detail) || strings.Contains(q.Detail, p.Detail)) {
				return "", false
			}
		}
		return "", true
	}
	if p.Tool != "save_memory" || !ProfileSection(p.Section) || p.Scope != "" || p.Area != "" || strings.TrimSpace(p.Detail) == "" {
		return "", false
	}
	const prefix = "style:"
	if keys, ok := strings.CutPrefix(p.Detail, prefix); ok {
		if !hasExample || p.Section != "communication" || slices.ContainsFunc(previous, func(q Proposal) bool { return strings.HasPrefix(q.Detail, prefix) }) {
			return "", false
		}
		var phrases []string
		for key := range strings.SplitSeq(keys, ",") {
			phrase := replyMoves[strings.TrimSpace(key)]
			if phrase == "" || len(phrases) >= 3 || slices.Contains(phrases, phrase) {
				return "", false
			}
			phrases = append(phrases, phrase)
		}
		return strings.Join(phrases, " "), true
	}
	return "", false
}
