package evals

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// Limits are shared by every process that compares models with one account.
type Limits struct {
	PlanDir string `json:"planDir,omitempty"`
	// Requests run at the same time, in all processes and for one setting.
	Parallel        int `json:"parallel"`
	ParallelSetting int `json:"parallelPerSetting"`
	// Connections opened within a minute.
	Connections int `json:"connectionsPerMinute"`
	// What the owner approved. Turns count once, with all their requests.
	Turns   int     `json:"turns"`
	Credits float64 `json:"credits"`
	// Budgets stop only builds from before policy. Now roles share the total.
	Budgets  map[string]Budget `json:"budgets,omitempty"`
	NotAfter time.Time         `json:"notAfter,omitzero"`
}

type Budget struct {
	Turns   int     `json:"turns"`
	Credits float64 `json:"credits"`
}

// policy says who may use the total when it gets short. It has its own file,
// because a build without it refuses unknown settings.
type policy struct {
	// Guides show how much each role should need. They stop nobody.
	Guides map[string]Budget `json:"guides,omitempty"`
	// Minimum is kept for each role until it has used that much.
	Minimum map[string]Budget `json:"minimum,omitempty"`
	// Finals is kept for the full set of these roles, before any other work.
	Finals map[string]Budget `json:"finals,omitempty"`
	// Last names roles that also leave this much to everyone else.
	Last map[string]Budget `json:"last,omitempty"`
}

func (b Budget) plus(o Budget) Budget { return Budget{b.Turns + o.Turns, b.Credits + o.Credits} }
func (b Budget) left(used Budget) Budget {
	return Budget{max(0, b.Turns-used.Turns), max(0, b.Credits-used.Credits)}
}

// allow decides about one more turn. The total always holds. Within its
// minimum a role may go on. Beyond it, others keep their minimum, and all
// work except a final leaves enough for the finals.
func (p policy) allow(l Limits, used, finals map[string]Budget, group string, final bool) error {
	var total, kept Budget
	for _, b := range used {
		total = total.plus(b)
	}
	if total.Turns >= l.Turns || total.Credits >= l.Credits {
		return fmt.Errorf("%w for all settings", errBudget)
	}
	// A minimum can name turns, credits or both. Zero means that it sets none.
	mine, has := p.Minimum[group]
	if has && (mine.Turns == 0 || used[group].Turns < mine.Turns) && (mine.Credits == 0 || used[group].Credits < mine.Credits) {
		return nil
	}
	for name, b := range p.Minimum {
		if name != group {
			kept = kept.plus(b.left(used[name]))
		}
	}
	_, first := p.Finals[group]
	if !final || !first {
		for name, b := range p.Finals {
			if name != group {
				kept = kept.plus(b.left(finals[name]))
			}
		}
		kept = kept.plus(p.Last[group])
	}
	if total.Turns+kept.Turns >= l.Turns || total.Credits+kept.Credits >= l.Credits {
		return fmt.Errorf("%w for %s for now: %d turns and %.0f credits are kept for the finals and minimums of other roles", errBudget, group, kept.Turns, kept.Credits)
	}
	return nil
}

type sharedState struct {
	Parallel    int               `json:"parallel"`
	Strikes     int               `json:"strikes,omitzero"`
	Refused     time.Time         `json:"refused,omitzero"`
	Until       time.Time         `json:"until,omitzero"`
	Connections []time.Time       `json:"connections,omitempty"`
	Used        map[string]Budget `json:"used,omitempty"`
	// The first process measures speed. The others wait until it leaves.
	Quiet []quiet `json:"quiet,omitempty"`
}

type quiet struct {
	PID     int       `json:"pid"`
	Setting string    `json:"setting"`
	Since   time.Time `json:"since,omitzero"`
}

// waits tells whether another process has asked for quiet.
func (v sharedState) waits() bool { return len(v.Quiet) > 0 && v.Quiet[0].PID != os.Getpid() }

// shared coordinates processes through files. A lock ends with its process, so
// a crash frees the place.
type shared struct {
	dir    string
	limits Limits
	unit   time.Duration // One second. A trial without a provider is faster.
}

var (
	errStopped = errors.New("stopped for every process")
	errBudget  = errors.New("the approved amount is used up")
)

// budgetOf groups settings that one approval covers.
func budgetOf(setting string) string {
	switch setting {
	case "kite-complex", "kite-conflict", "kite-report":
		return "kite"
	case "robin-long":
		return "robin"
	}
	return setting
}

func openShared(home string) (*shared, error) {
	s := &shared{dir: filepath.Join(home, "shared"), unit: time.Second}
	if err := os.MkdirAll(filepath.Join(s.dir, "slots"), 0o700); err != nil {
		return nil, err
	}
	var err error
	s.limits, err = readLimits(home)
	return s, err
}

func readLimits(home string) (l Limits, err error) {
	data, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(data, &l, json.RejectUnknownMembers(true)); err != nil {
		return l, err
	}
	if l.Parallel < 1 || l.ParallelSetting < 1 || l.Connections < 1 || l.Turns < 1 || l.Credits <= 0 {
		return l, errors.New("settings.json needs positive limits")
	}
	return l, nil
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func tryLock(path string) (*os.File, bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return f, true, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, false, nil
	}
	return nil, false, err
}

// change updates the state that all processes read.
func (s *shared) change(update func(*sharedState)) error {
	f, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var v sharedState
	path := filepath.Join(s.dir, "state.json")
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &v); err != nil {
			return fmt.Errorf("shared state: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if v.Parallel < 1 {
		v.Parallel = s.limits.Parallel
	}
	if v.Used == nil {
		v.Used = map[string]Budget{}
	}
	// A crashed process leaves the queue.
	v.Quiet = slices.DeleteFunc(v.Quiet, func(q quiet) bool { return errors.Is(syscall.Kill(q.PID, 0), syscall.ESRCH) })
	update(&v)
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return err
	}
	return replaceFile(path, data)
}

func replaceFile(path string, data []byte) error {
	next := fmt.Sprintf("%s.%d", path, os.Getpid())
	if err := os.WriteFile(next, data, 0o600); err != nil {
		return err
	}
	return os.Rename(next, path)
}

func (s *shared) stopFile() string { return filepath.Join(s.dir, "STOP") }

// stop ends all runs until someone clears it.
func (s *shared) stop(reason string) error {
	return os.WriteFile(s.stopFile(), []byte(time.Now().Format(time.RFC3339)+" "+reason+"\n"), 0o600)
}

func (s *shared) stopped() error {
	data, err := os.ReadFile(s.stopFile())
	if errors.Is(err, os.ErrNotExist) {
		if end := s.limits.NotAfter; !end.IsZero() && time.Now().After(end) {
			return fmt.Errorf("%w: no turn starts after %s", errStopped, end.Format(time.RFC3339))
		}
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", errStopped, data)
}

// begin waits for a free place and books one turn. The place belongs to this
// process until release.
func (s *shared) begin(ctx context.Context, setting string, final bool) (release func(), err error) {
	mine, err := s.slot(ctx, setting+"-", func(sharedState) int { return s.limits.ParallelSetting })
	if err != nil {
		return nil, err
	}
	all, err := s.slot(ctx, "", func(v sharedState) int { return min(v.Parallel, s.limits.Parallel) })
	if err != nil {
		_ = mine.Close()
		return nil, err
	}
	free := func() { _ = all.Close(); _ = mine.Close() }
	// The owner can change the amounts while runs go on.
	limits, err := readLimits(filepath.Dir(s.dir))
	var rules policy
	if err = errors.Join(err, readJSON(filepath.Join(filepath.Dir(s.dir), "policy.json"), &rules)); err != nil {
		free()
		return nil, err
	}
	var refused error
	group := budgetOf(setting)
	err = s.change(func(v *sharedState) {
		var finals map[string]Budget
		if refused = readJSON(s.finalsFile(), &finals); refused != nil {
			return
		}
		if refused = rules.allow(limits, v.Used, finals, group, final); refused == nil {
			v.Used[group] = v.Used[group].plus(Budget{Turns: 1})
			refused = s.addFinal(final, group, Budget{Turns: 1})
		}
	})
	if err = errors.Join(err, refused); err != nil {
		free()
		return nil, err
	}
	return free, nil
}

func (s *shared) finalsFile() string { return filepath.Join(s.dir, "finals.json") }

// addFinal books use of the full set. The caller holds the lock.
func (s *shared) addFinal(final bool, group string, b Budget) error {
	if !final {
		return nil
	}
	used := map[string]Budget{}
	if err := readJSON(s.finalsFile(), &used); err != nil {
		return err
	}
	used[group] = used[group].plus(b)
	data, err := json.Marshal(used, json.Deterministic(true))
	if err != nil {
		return err
	}
	return replaceFile(s.finalsFile(), data)
}

func (s *shared) slot(ctx context.Context, prefix string, limit func(sharedState) int) (*os.File, error) {
	for {
		if err := s.stopped(); err != nil {
			return nil, err
		}
		var v sharedState
		if err := s.change(func(now *sharedState) {
			// Come back slowly after a quiet minute.
			if now.Parallel < s.limits.Parallel && time.Since(now.Refused) > 60*s.unit {
				now.Parallel++
				now.Strikes, now.Refused = 0, time.Now()
			}
			v = *now
		}); err != nil {
			return nil, err
		}
		if v.waits() {
			if err := pause(ctx, 500*time.Millisecond); err != nil {
				return nil, err
			}
			continue
		}
		if wait := time.Until(v.Until); wait > 0 {
			if err := pause(ctx, min(wait, 2*time.Second)); err != nil {
				return nil, err
			}
			continue
		}
		n := limit(v)
		for _, i := range rand.Perm(n) {
			f, ok, err := tryLock(filepath.Join(s.dir, "slots", fmt.Sprintf("%s%d", prefix, i)))
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			// Quiet may have been asked for in between.
			var late bool
			if err := s.change(func(v *sharedState) { late = v.waits() }); err != nil || late {
				_ = f.Close()
				if err != nil {
					return nil, err
				}
				break
			}
			return f, nil
		}
		if err := pause(ctx, 100*time.Millisecond+rand.N(150*time.Millisecond)); err != nil {
			return nil, err
		}
	}
}

const quietLimit = 10 * time.Minute

// quiet waits for its turn and until no other request runs. Leave ends it.
func (s *shared) quiet(ctx context.Context, setting string) (leave func() error, err error) {
	me := os.Getpid()
	leave = func() error {
		return s.change(func(v *sharedState) {
			v.Quiet = slices.DeleteFunc(v.Quiet, func(q quiet) bool { return q.PID == me })
		})
	}
	if err := s.change(func(v *sharedState) { v.Quiet = append(v.Quiet, quiet{PID: me, Setting: setting}) }); err != nil {
		return nil, err
	}
	for {
		if err := s.stopped(); err != nil {
			return nil, errors.Join(err, leave())
		}
		first := false
		if err := s.change(func(v *sharedState) { first = !v.waits() }); err != nil {
			return nil, errors.Join(err, leave())
		}
		busy := !first
		for i := 0; first && i < s.limits.Parallel; i++ {
			f, ok, err := tryLock(filepath.Join(s.dir, "slots", fmt.Sprint(i)))
			if err != nil {
				return nil, errors.Join(err, leave())
			}
			if ok {
				_ = f.Close()
			}
			busy = busy || !ok
		}
		if !busy {
			return leave, s.change(func(v *sharedState) { v.Quiet[0].Since = time.Now() })
		}
		if err := pause(ctx, 500*time.Millisecond); err != nil {
			return nil, errors.Join(err, leave())
		}
	}
}

// connecting spreads new connections over time.
func (s *shared) connecting(ctx context.Context) error {
	for {
		wait := time.Duration(0)
		if err := s.change(func(v *sharedState) {
			now := time.Now()
			for len(v.Connections) > 0 && now.Sub(v.Connections[0]) > time.Minute {
				v.Connections = v.Connections[1:]
			}
			if len(v.Connections) >= s.limits.Connections {
				wait = time.Minute - now.Sub(v.Connections[0])
				return
			}
			v.Connections = append(v.Connections, now)
		}); err != nil || wait == 0 {
			return err
		}
		if err := pause(ctx, min(wait, time.Second)+rand.N(200*time.Millisecond)); err != nil {
			return err
		}
	}
}

// refused halves the shared pace and holds everyone back for a while.
func (s *shared) refused() error {
	return s.change(func(v *sharedState) {
		now := time.Now()
		if now.Before(v.Until) {
			return // Requests that were already running when the pause began.
		}
		v.Strikes = min(v.Strikes+1, 5)
		v.Parallel = max(1, v.Parallel/2)
		v.Refused = now
		v.Until = now.Add(time.Duration(1<<v.Strikes)*2*s.unit + rand.N(s.unit))
	})
}

func (s *shared) spend(setting string, credits float64, final bool) error {
	var failed error
	err := s.change(func(v *sharedState) {
		group := budgetOf(setting)
		v.Used[group] = v.Used[group].plus(Budget{Credits: credits})
		failed = s.addFinal(final, group, Budget{Credits: credits})
	})
	return errors.Join(err, failed)
}

// StopAll sets or clears the switch that every process checks before a turn.
func StopAll(home, reason, clear string) error {
	s, err := openShared(home)
	if err != nil {
		return err
	}
	switch {
	case (reason == "") == (clear == ""):
		return errors.New("give either a reason to stop or a reason to go on")
	case reason != "":
		return s.stop(reason)
	}
	data, err := os.ReadFile(s.stopFile())
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(s.dir, "stops.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(log, "%scleared %s: %s\n", data, time.Now().Format(time.RFC3339), clear)
	return errors.Join(err, log.Close(), os.Remove(s.stopFile()))
}
