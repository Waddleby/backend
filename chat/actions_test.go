package chat

import (
	"encoding/json/v2"
	"errors"
	"testing"
)

func TestRejectUnrelatedWorkPayload(t *testing.T) {
	// Preview and undo have no booking or watch payload. Reject the entire
	// command before a receipt is reserved or any workspace changes occur.
	for _, c := range []WorkChange{
		{Action: "preview_morning", Booking: &BookingUpdate{Title: "Visit"}},
		{Action: "undo_adaptation", Target: newID(), Cooldown: "1h"},
		{Action: "booking_update", Rev: 1, Booking: &BookingUpdate{}, Restore: 2},
		{Action: "confirm_write", Target: newID(), Rev: 1, RunID: newID()},
	} {
		c.ChatID, c.Mode, c.CommandID = newID(), ProtocolMode, newID()
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := new(Store).ChangeWork(t.Context(), raw); !errors.Is(err, ErrWorkInvalid) {
			t.Errorf("%s accepted unrelated data: %v", c.Action, err)
		}
	}
}
