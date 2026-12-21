package chat

import (
	"testing"
	"time"
)

func TestBlockReplan(t *testing.T) {
	start := time.Date(2027, 1, 4, 11, 0, 0, 0, time.UTC)
	noon := start.Add(time.Hour)
	blocked := []appointment{{start: noon, end: noon.Add(time.Hour)}}
	end := noon.Add(2 * time.Hour)
	quiet := func(time.Time) bool { return false }
	plan := func() Capacity {
		c := Capacity{Blocks: []FocusBlock{{Minutes: 45, Deadline: &noon}, {Minutes: 45}, {Minutes: 20}}}
		gaps, free := focusGaps(start, end, blocked, quiet)
		c.Free = free
		assignBlocks(c.Blocks, gaps)
		return c
	}
	c := plan()
	if c.Free != 120 || c.Blocks[0].Start.Hour() != 11 || c.Blocks[1].Start.Hour() != 13 || c.Blocks[2].Start != nil {
		t.Fatalf("fragmented day %+v", c)
	}
	blocked = append(blocked, appointment{start: start, end: noon})
	c = plan()
	if c.Free != 60 || c.Blocks[0].Start != nil || c.Blocks[1].Start.Hour() != 13 {
		t.Fatal("deadline or overlap", c)
	}
}

func TestFocusWindow(t *testing.T) {
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return start.Add(time.Duration(m) * time.Minute) }
	busy := []appointment{{start: at(20), end: at(40)}, {start: at(-15), end: at(25)}}
	gaps, free := focusGaps(start, at(60), busy, func(time.Time) bool { return false })
	if free != 20 || len(gaps) != 1 {
		t.Fatal("overlapping meetings", gaps, free)
	}
	blocks := []FocusBlock{{Minutes: 45}, {Minutes: 20}}
	assignBlocks(blocks, gaps)
	if got := firstFocus(blocks, true); got == nil || got.focus().Window != "10:40–11:00 · 20 min" {
		t.Fatal(got)
	}
	if firstFocus(blocks[:1], true) != nil {
		t.Fatal("task exceeds gap")
	}
	if firstFocus(blocks[:1], false).focus().Window != "" {
		t.Fatal("guessed availability")
	}
	gaps, free = focusGaps(start.Add(time.Second), at(60).Add(-time.Second), nil, func(v time.Time) bool { return v.Before(at(10)) || !v.Before(at(55)) })
	if free != 45 || len(gaps) != 1 {
		t.Fatal("quiet time", gaps, free)
	}
	assignBlocks(blocks[:1], gaps)
	if got := firstFocus(blocks, true); got == nil || got.focus().Window != "10:10–10:55 · 45 min" {
		t.Fatal(got)
	}
	_, free = focusGaps(start.Add(time.Second), at(60).Add(-time.Second), nil, func(time.Time) bool { return false })
	if free != 58 {
		t.Fatal("partial minutes counted", free)
	}
}
