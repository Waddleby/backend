package home

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"
)

type statistic struct {
	ID   string `json:"statistic_id"`
	Unit string `json:"display_unit_of_measurement"`
	Mean int    `json:"mean_type"`
	Sum  bool   `json:"has_sum"`
}

// kind is empty if Home Assistant keeps nothing Pip could read.
func (s statistic) kind() string {
	switch {
	case s.Sum:
		return "meter"
	case s.Mean != 0:
		return "measurement"
	}
	return ""
}

// statistics returns those of the shared devices. Statistics without a device,
// such as imported utility data, cannot be shared and stay out.
func (c *Client) statistics(ctx context.Context, s *session) ([]statistic, error) {
	var all []statistic
	if err := s.call(ctx, "recorder/list_statistic_ids", nil, &all); err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(x statistic) bool { return !c.visible[x.ID] || x.kind() == "" })
	slices.SortFunc(all, func(a, b statistic) int { return strings.Compare(a.ID, b.ID) })
	return all, nil
}

func (c *Client) deviceName(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.live[id].label(c.labels[id])
}

type statisticChoice struct {
	Device string `json:"device"`
	Name   string `json:"name,omitempty"`
	Unit   string `json:"unit,omitempty"`
	Kind   string `json:"kind"`
}

func (c *Client) listStatistics(ctx context.Context, s *session, in arguments, _ *time.Location) (any, error) {
	all, err := c.statistics(ctx, s)
	if err != nil {
		return nil, err
	}
	list := []statisticChoice{}
	for _, x := range all {
		choice := statisticChoice{x.ID, c.deviceName(x.ID), x.Unit, x.kind()}
		if matches(in["search"], choice.Device, choice.Name) {
			list = append(list, choice)
		}
	}
	list, omitted := fit(list, answerLimit)
	return struct {
		Statistics []statisticChoice `json:"statistics"`
		Omitted    int               `json:"omitted,omitzero"`
		Note       string            `json:"note,omitempty"`
	}{list, omitted, "Only devices the owner shares are listed."}, nil
}

// matches finds every word of a search in the given texts.
func matches(search string, texts ...string) bool {
	text := strings.ToLower(strings.Join(texts, " "))
	for word := range strings.FieldsSeq(strings.ToLower(search)) {
		if !strings.Contains(text, word) {
			return false
		}
	}
	return true
}

// Each period with its shortest length and the longest range it is chosen for.
var statisticPeriods = []struct {
	name         string
	length, span time.Duration
}{
	{"5minute", 5 * time.Minute, 6 * time.Hour},
	{"hour", time.Hour, 3 * 24 * time.Hour},
	{"day", 24 * time.Hour, 92 * 24 * time.Hour},
	{"week", 7 * 24 * time.Hour, 2 * 366 * 24 * time.Hour},
	{"month", 28 * 24 * time.Hour, math.MaxInt64},
}

const statisticRows = 300

func statisticPeriod(name string, from, to time.Time) (string, bool) {
	span := to.Sub(from)
	for _, p := range statisticPeriods {
		// Five-minute rows are only kept for about ten days.
		if name == "" && span <= p.span && (p.name != "5minute" || time.Since(from) < 9*24*time.Hour) || name == p.name {
			return p.name, span/p.length <= statisticRows
		}
	}
	return "", false
}

type statisticRow struct {
	From    time.Time `json:"from"`
	Average *float64  `json:"average,omitempty"`
	Low     *float64  `json:"low,omitempty"`
	High    *float64  `json:"high,omitempty"`
	Change  *float64  `json:"change,omitempty"`
}

func (c *Client) readStatistics(ctx context.Context, s *session, in arguments, zone *time.Location) (any, error) {
	if !c.visible[in["device"]] {
		return nil, ErrDevice
	}
	from, err := time.Parse(time.RFC3339, in["from"])
	to, e := time.Parse(time.RFC3339, in["to"])
	if err != nil || e != nil || !from.Before(to) || from.After(time.Now()) {
		return nil, ErrRequest
	}
	period, ok := statisticPeriod(in["period"], from, to)
	if !ok {
		return nil, ErrRequest
	}
	all, err := c.statistics(ctx, s)
	if err != nil {
		return nil, err
	}
	out := struct {
		Device      string         `json:"device"`
		Name        string         `json:"name,omitempty"`
		Unit        string         `json:"unit,omitempty"`
		Kind        string         `json:"kind,omitempty"`
		Period      string         `json:"period"`
		From        time.Time      `json:"from"`
		To          time.Time      `json:"to"`
		TotalChange *float64       `json:"totalChange,omitempty"`
		Rows        []statisticRow `json:"rows"`
		Omitted     int            `json:"omitted,omitzero"`
		Note        string         `json:"note,omitempty"`
	}{Device: in["device"], Name: c.deviceName(in["device"]), Period: period, From: from.In(zone), To: to.In(zone), Rows: []statisticRow{}}
	i := slices.IndexFunc(all, func(x statistic) bool { return x.ID == out.Device })
	if i < 0 {
		out.Note = "Home Assistant keeps no long-term statistics for this device."
		return out, nil
	}
	out.Unit, out.Kind = all[i].Unit, all[i].kind()
	types := []string{"mean", "min", "max"}
	if out.Kind == "meter" {
		types = []string{"change"}
	}
	var rows map[string][]struct {
		Start  int64    `json:"start"` // milliseconds
		Mean   *float64 `json:"mean"`
		Min    *float64 `json:"min"`
		Max    *float64 `json:"max"`
		Change *float64 `json:"change"`
	}
	if err := s.call(ctx, "recorder/statistics_during_period", map[string]any{
		"start_time": from.UTC().Format(time.RFC3339), "end_time": to.UTC().Format(time.RFC3339),
		"statistic_ids": []string{out.Device}, "period": period, "types": types,
	}, &rows); err != nil {
		return nil, err
	}
	total := 0.0
	for _, row := range rows[out.Device] {
		out.Rows = append(out.Rows, statisticRow{time.UnixMilli(row.Start).In(zone), rounded(row.Mean), rounded(row.Min), rounded(row.Max), rounded(row.Change)})
		if row.Change != nil {
			total += *row.Change
		}
	}
	if len(out.Rows) == 0 {
		out.Note = "Home Assistant has no statistics for this device in this period."
	} else if out.Kind == "meter" {
		out.TotalChange = rounded(&total)
	}
	out.Rows, out.Omitted = fit(out.Rows, answerLimit)
	return out, nil
}

func rounded(v *float64) *float64 {
	if v == nil {
		return nil
	}
	return new(math.Round(*v*1000) / 1000)
}
