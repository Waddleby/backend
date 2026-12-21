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

func TestIdlePreviewExpires(t *testing.T) {
	var p preview
	p.update("id", "", "reading")
	shown := map[string]string{}
	p.snapshot(shown)
	p.items["id"] = prefix{phase: "reading"}
	if frames, _ := p.snapshot(map[string]string{}); len(frames) != 0 {
		t.Fatal("stale reconnect", frames)
	}
	if frames, _ := p.snapshot(shown); len(frames) != 1 || len(shown) != 0 {
		t.Fatal("stale viewer", frames)
	}
}
