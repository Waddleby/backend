package agenttools

import (
	"encoding/json/v2"
	"errors"
)

// The two tools of a connected home. The gateway adds permissions and
// approvals.
const (
	HomeHistory = "read_device_history"
	HomeControl = "control_device"
)

// HomeTool describes one tool as Pip sees it. Fields lists its string arguments,
// with ! after a required one.
type HomeTool struct {
	Name, Help, Fields string
	Read               bool
}

var HomeTools = []HomeTool{
	{HomeHistory, "Read what Home Assistant recorded for one shared device. Find the exact ID with search_home first. from and to are ISO 8601 with offset, at most 31 days apart. Long numeric series come back as time-weighted averages with lows and highs.", "device! from! to!", true},
	{HomeControl, "Propose one action for one device the owner allowed, such as turn_on for light.desk. Find the exact ID with search_home first. data is a JSON object encoded as a string with the action’s parameters, such as {\"brightness_pct\":40}. The owner approves every action. Report it as pending until then.", "device! action! data", false},
}

// HomeRefusal tells Pip what the owner can do. It never names a device that is
// not shared.
func HomeRefusal(err error) map[string]string {
	switch {
	case errors.Is(err, ErrHomeDevice):
		return map[string]string{"state": "denied", "error": "The owner has not allowed actions for this device. They can change that in Settings → Connectors → Home Assistant. Do not use another device instead."}
	case errors.Is(err, ErrHomeRequest):
		return map[string]string{"state": "denied", "error": "Home Assistant does not offer this action or parameter for the device. Nothing was requested."}
	}
	return map[string]string{"state": "unavailable", "error": "The device or Home Assistant is not reachable right now. Nothing was requested."}
}

var (
	ErrHomeDevice  = errors.New("device is not shared")
	ErrHomeRequest = errors.New("invalid Home Assistant request")
)

// HomeAction is one proposed change to one device. Data is a JSON object with
// the parameters of the action.
type HomeAction struct {
	Device string `json:"device"`
	Action string `json:"action"`
	Data   string `json:"data,omitempty"`
}

// ParseHomeAction accepts an action of the device's own domain. A second
// target, script or template never fits.
func ParseHomeAction(raw string, allowed func(device string) bool) (HomeAction, map[string]any, error) {
	var a HomeAction
	if json.Unmarshal([]byte(raw), &a, json.RejectUnknownMembers(true)) != nil {
		return a, nil, ErrHomeRequest
	}
	if a.Data == "" {
		a.Data = "{}"
	}
	if !allowed(a.Device) {
		return a, nil, ErrHomeDevice
	}
	data, ok := a.Proposal().EntityData()
	if !ok {
		return a, nil, ErrHomeRequest
	}
	return a, data, nil
}

func (a HomeAction) Proposal() Proposal {
	return Proposal{Destination: a.Device, Title: a.Action, Detail: a.Data}
}
