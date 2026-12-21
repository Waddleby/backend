package push

import (
	"encoding/hex"
	"time"
)

// DeviceToken normalizes APNs device identities before deduplication.
func DeviceToken(value string) (string, bool) {
	if len(value) < 32 || len(value) > 512 {
		return "", false
	}
	token, err := hex.DecodeString(value)
	if err != nil {
		return "", false
	}
	return hex.EncodeToString(token), true
}

// QuietUntil returns the next local 07:30 during device quiet hours.
// Constructing the wall time on the target date accounts for DST changes.
func QuietUntil(now time.Time, zone string, quiet bool) (time.Time, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil || !quiet {
		return time.Time{}, err
	}
	local := now.In(loc)
	morning := time.Date(local.Year(), local.Month(), local.Day(), 7, 30, 0, 0, loc)
	switch {
	case now.Before(morning):
		return morning, nil
	case local.Hour() >= 21:
		return morning.AddDate(0, 0, 1), nil
	default:
		return time.Time{}, nil
	}
}

func (o Outcome) Receipt() string {
	switch o {
	case Sent:
		return "accepted"
	case Retry:
		return "retry"
	case Rejected:
		return "rejected"
	case Unregistered:
		return "unregistered"
	default:
		return ""
	}
}
