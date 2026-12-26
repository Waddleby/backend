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

// QuietUntil returns the end of quiet hours if they apply on this device.
// Start and end are minutes after midnight in the zone of the device.
// Constructing the wall time on the target date accounts for DST changes.
func QuietUntil(now time.Time, zone string, start, end int) (time.Time, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil || start == end {
		return time.Time{}, err
	}
	local := now.In(loc)
	minute := local.Hour()*60 + local.Minute()
	until := time.Date(local.Year(), local.Month(), local.Day(), end/60, end%60, 0, 0, loc)
	switch {
	case start > end && minute >= start:
		return until.AddDate(0, 0, 1), nil
	case minute < end && (start > end || minute >= start):
		return until, nil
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
