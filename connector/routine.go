package connector

import "math"

// Sample is an adapter-identified low-risk transition. Never guess it from
// event prose. The full range survives a debounce window, including spikes.
type Sample struct {
	Kind    string  `json:"kind"`
	Low     float64 `json:"low,omitzero"`
	High    float64 `json:"high,omitzero"`
	Changes int     `json:"changes"`
}

func (v Sample) Valid() bool {
	if v.Changes < 1 || v.Low > v.High || math.IsNaN(v.Low) || math.IsNaN(v.High) || v.Low < -1e7 || v.High > 1e7 {
		return false
	}
	switch v.Kind {
	case "light-on", "light-off":
		return v.Low == 0 && v.High == 0
	case "celsius", "fahrenheit", "humidity", "illuminance":
		return true
	}
	return false
}
