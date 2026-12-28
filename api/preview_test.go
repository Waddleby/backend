package api

import (
	"fmt"
	"testing"

	"waddleby.local/waddleby/turn"
)

func BenchmarkProgressSnapshot(b *testing.B) {
	for _, count := range []int{1, 4, 8} {
		b.Run(fmt.Sprintf("%d_viewers", count), func(b *testing.B) {
			var p preview
			viewers := make([]map[string]string, count)
			for i := range viewers {
				viewers[i] = map[string]string{}
			}
			for b.Loop() {
				for _, phase := range []turn.Phase{"reading", "writing", "finishing", ""} {
					p.update("message", "", phase)
					for _, shown := range viewers {
						p.snapshot(shown)
					}
				}
			}
		})
	}
}
