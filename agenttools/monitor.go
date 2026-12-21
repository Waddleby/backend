package agenttools

import (
	"regexp"
	"strconv"
	"strings"
)

var decimalValue = regexp.MustCompile(`^(0|[1-9][0-9]{0,10})(\.[0-9]{1,4})?$`)
var measureUnit = regexp.MustCompile(`^[a-zA-Z%°]{1,12}$`)

// Measured compares decimal thresholds as scaled integers. Money is never
// rounded into a match. A source in another currency is not comparable.
func Measured(raw string) (int64, bool) {
	if !decimalValue.MatchString(raw) {
		return 0, false
	}
	whole, fraction, _ := strings.Cut(raw, ".")
	value, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", 4-len(fraction)), 10, 64)
	return value, err == nil
}

func (p Proposal) validMonitor() bool {
	if !PublicBrief(p.Detail) || p.TaskID != "" && !uuid.MatchString(p.TaskID) {
		return false
	}
	if p.Compare == "changed" || p.Compare == "available" {
		return p.Unit == "" && p.Threshold == ""
	}
	_, ok := Measured(p.Threshold)
	return ok && measureUnit.MatchString(p.Unit)
}
