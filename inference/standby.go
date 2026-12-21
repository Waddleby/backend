package inference

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// Standby prepares one single-use Codex process per active tool profile.
// It never starts a thread, sends history or runs inference in advance.
// Research always starts cold with its own web configuration.
type Standby struct {
	plain, tools slot
	cancel       context.CancelFunc
	wg           sync.WaitGroup
}

// The producer keeps the reservation until it discards the process or
// a taker accepts it. A slot never queues a second spare.
type slot struct {
	ctx     context.Context
	wg      *sync.WaitGroup
	dynamic bool
	ready   chan *process
	busy    chan struct{}
}

func NewStandby(ctx context.Context) *Standby {
	ctx, cancel := context.WithCancel(ctx)
	p := &Standby{cancel: cancel}
	p.plain = slot{ctx, &p.wg, false, make(chan *process), make(chan struct{}, 1)}
	p.tools = slot{ctx, &p.wg, true, make(chan *process), make(chan struct{}, 1)}
	return p
}

// Close joins unused children after all callers of Run have returned.
func (p *Standby) Close() {
	p.cancel()
	p.wg.Wait()
}

func (p *Standby) slot(s *session) *slot {
	if p == nil || s.research {
		return nil
	}
	if s.dynamicTools() {
		return &p.tools
	}
	return &p.plain
}

func (s *slot) take() *process {
	if s != nil {
		select {
		case p := <-s.ready:
			// Release the reservation before this caller prepares its successor.
			<-s.busy
			return p
		default:
		}
	}
	return nil
}

// A burst uses ordinary cold starts instead of waiting on a speculative one.
// Expiry does not refill a slot. An idle agent generates no traffic.
func (s *slot) prepare() {
	if s == nil || s.ctx.Err() != nil {
		return
	}
	select {
	case s.busy <- struct{}{}:
	default:
		return
	}
	s.wg.Go(func() {
		p, err := launch(s.dynamic, false)
		if err != nil {
			<-s.busy
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
		defer cancel()
		stop := context.AfterFunc(ctx, p.abort)
		err = p.wire.initialize()
		if stop() && err == nil {
			select {
			case s.ready <- p:
				return
			case <-ctx.Done():
			}
		}
		p.abort()
		_ = p.close()
		<-s.busy
	})
}

type process struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	wire   session
	stdin  io.WriteCloser
	join   func()
}

func launch(dynamic, research bool) (*process, error) {
	home, codexHome := os.Getenv("HOME"), os.Getenv("CODEX_HOME")
	if !filepath.IsAbs(home) || !filepath.IsAbs(codexHome) {
		return nil, errors.New("dedicated agent home required")
	}
	args := []string{"app-server", "--stdio", "--strict-config", "--enable", "skip_host_skill_discovery",
		"-c", `web_search="` + webMode(research) + `"`, "-c", "analytics.enabled=false", "-c", "project_doc_max_bytes=0",
		"-c", `forced_login_method="chatgpt"`, "-c", `history.persistence="none"`, "-c", "check_for_update_on_startup=false"}
	// The pinned Codex runtime uses its isolated function host to dispatch
	// dynamic tools and hosted web search. Keep shell, network, files and provider integrations off.
	if dynamic || research {
		args = append(args, "--enable", "code_mode_host")
	} else {
		args = append(args, "--disable", "code_mode_host")
	}
	for _, feature := range disabled {
		args = append(args, "--disable", feature)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "codex", args...)
	cmd.Dir = "/tmp"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "CODEX_HOME=" + codexHome}
	// Leave stderr disconnected. Diagnostics can contain private account or chat data.
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}

	p := &process{cmd: cmd, cancel: cancel, stdin: in, wire: session{tools: dynamic, research: research, in: out, out: in}}
	p.join = p.wire.startReader()
	return p, nil
}

// Closing stdout wakes the scanner even if a descendant inherited the pipe.
func (p *process) abort() {
	p.cancel()
	_ = p.wire.in.Close()
}

func (p *process) close() error {
	defer p.abort()
	timer := time.AfterFunc(5*time.Second, p.abort)
	defer timer.Stop()
	_ = p.stdin.Close()
	p.join()
	return p.cmd.Wait()
}
