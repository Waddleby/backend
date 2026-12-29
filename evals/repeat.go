package evals

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Repeat runs the named cases with the named combinations, without stages. It
// compares two wordings of an instruction, not models. Finished trials stay.
func (m *Comparison) Repeat(ctx context.Context, names, ids []string, trials int) error {
	var jobs []job
	for _, name := range names {
		c, err := m.parseCombo(name)
		if err != nil {
			return err
		}
		for _, s := range m.cases {
			if !slices.Contains(ids, s.ID) {
				continue
			}
			for n := 1; n <= trials; n++ {
				if !slices.ContainsFunc(m.records[c], func(r trialRecord) bool { return r.Case == s.ID && r.Trial == n }) {
					jobs = append(jobs, job{c, s, n})
				}
			}
		}
	}
	// Mix wordings and models, so that all meet the same load.
	slices.SortStableFunc(jobs, func(a, b job) int { return a.trial - b.trial })
	stop, err := m.start()
	if err != nil {
		return err
	}
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failed error
	next := make(chan job)
	for range max(1, m.Parallel) {
		wg.Go(func() {
			for j := range next {
				r, err := m.trial(ctx, j.combo, j.s, j.trial, "")
				mu.Lock()
				if err == nil {
					err = appendTrial(m.file(j.combo), r)
					_, _ = fmt.Fprintf(m.Out, "%-22s %-34s #%d %6d ms %5.2f %v\n", j.combo, j.s.ID, j.trial, r.MS, r.Credits, r.Failures)
				}
				if err != nil {
					failed = errors.Join(failed, err)
					cancel()
				}
				mu.Unlock()
			}
		})
	}
feed:
	for _, j := range jobs {
		select {
		case next <- j:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	return errors.Join(failed, m.readRecords())
}
