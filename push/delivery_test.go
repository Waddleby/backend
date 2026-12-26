package push

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestDeviceQuietHours(t *testing.T) {
	for _, tc := range []struct{ at, want string }{
		{"2027-03-27T19:59:00Z", ""},
		{"2027-03-27T20:00:00Z", "2027-03-28T05:30:00Z"},
		{"2027-03-28T05:29:00Z", "2027-03-28T05:30:00Z"},
		{"2027-03-28T05:30:00Z", ""},
		{"2027-10-30T19:00:00Z", "2027-10-31T06:30:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		until, err := QuietUntil(now, "Europe/Zurich", 21*60, 7*60+30)
		if err != nil || (tc.want == "" && !until.IsZero()) || (tc.want != "" && until.UTC().Format(time.RFC3339) != tc.want) {
			t.Errorf("%s: got %v, %v", tc.at, until, err)
		}
	}
}
