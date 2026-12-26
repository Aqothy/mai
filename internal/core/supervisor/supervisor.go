// Package supervisor runs the agents' processes. It decides nothing: it starts and ends what the kernel
// asks for, and reports each process's start and its one end.
//
// An agent and everything that comes of it are its scope, which ends as a whole: when the agent is asked to
// stop, when it exits or crashes by itself, and when the daemon dies, however that happens. Left alone is
// only what an agent daemonized: a process in a session of its own whose parent exited while the agent ran,
// as a terminal leaves it too.
package supervisor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/effects"
	"github.com/Aqothy/maiD/internal/core/model"
)

// grace is how long an agent has to finish once its stdin is closed, and again after SIGTERM: Claude Code
// writes its session file at the end of its stdin, and loses the last message if SIGTERM comes sooner. Both
// waits are claude-agent-sdk-python's (close() in subprocess_cli.py, and its issue #625).
var grace = 5 * time.Second // the tests wait less

// Supervisor is effects.Agents with real processes.
type Supervisor struct {
	drivers map[string]adapter.Driver
	host    *host
	quit    context.CancelFunc
	ready   chan struct{} // closed once agents can start
	running sync.WaitGroup

	mu     sync.Mutex
	env    []string // the person's shell's
	procs  map[int]process
	closed bool
}

// process is the last one started on its slot.
type process struct {
	gen        model.Gen
	stop, kill context.CancelFunc
}

// agent is a process that runs, with its scope.
type agent struct {
	*scope
	input  io.WriteCloser
	output *output
	env    []string
	exited chan struct{} // closed after err is set
	err    error
}

// input is an agent's stdin as its adapter has it. Closing it is a stop, which does close it: a session that is
// alone on its process is released so, and the agent may hang instead of exiting.
type input struct {
	io.WriteCloser
	stop func()
}

func (i input) Close() error {
	i.stop()
	return nil
}

// reports is what *effects.Process hears.
type reports interface {
	adapter.Stream
	Started(adapter.Instance, model.Caps)
	Exited(why string)
}

// New makes a supervisor of the agents that drivers has, by their provider. It keeps in dir what the next
// one needs if this daemon is killed, and first ends what such a daemon left running.
func New(dir string, drivers map[string]adapter.Driver) (*Supervisor, error) {
	return newSupervisor(dir, cmp.Or(os.Getenv("SHELL"), "/bin/sh"), drivers)
}

func newSupervisor(dir, shell string, drivers map[string]adapter.Driver) (*Supervisor, error) {
	h, err := newHost(dir, shell)
	if err != nil {
		return nil, err
	}
	contained := map[string]adapter.Driver{}
	for provider, d := range drivers {
		contained[provider] = adapter.Contained(d)
	}
	ctx, quit := context.WithCancel(context.Background())
	s := &Supervisor{drivers: contained, host: h, quit: quit, ready: make(chan struct{}), env: os.Environ(), procs: map[int]process{}}
	s.running.Go(func() {
		defer close(s.ready)
		var both sync.WaitGroup
		// Before any agent starts: an old one may still write the session that a new one is to resume.
		both.Go(h.sweep)
		both.Go(func() { s.readEnvironment(ctx) })
		both.Wait()
	})
	return s, nil
}

// Start implements effects.Agents.
func (s *Supervisor) Start(in model.Instance, p *effects.Process) {
	s.start(p.Slot, p.Gen, s.drivers[in.Provider], in.Settings, p.Folder, p)
}

func (s *Supervisor) start(slot int, gen model.Gen, d adapter.Driver, settings, folder string, out reports) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		out.Exited("")
		return
	}
	killed, kill := context.WithCancel(context.Background())
	stopped, stop := context.WithCancel(killed)
	s.procs[slot] = process{gen, stop, kill}
	s.running.Go(func() {
		defer kill()
		var err error
		if d == nil {
			err = errors.New("maiD has no adapter for it")
		} else {
			err = s.run(d, d.Describe(settings), folder, stopped, killed, stop, out)
		}
		why := ""
		if err != nil {
			why = err.Error()
			log.Printf("an agent's process ends: %v", err)
		}
		out.Exited(why)
	})
}

// Stop implements effects.Agents.
func (s *Supervisor) Stop(slot int, gen model.Gen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.procs[slot]; ok && p.gen == gen {
		p.stop()
	}
}

// Kill implements effects.Agents.
func (s *Supervisor) Kill(slot int, gen model.Gen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.procs[slot]; ok && p.gen == gen {
		p.kill()
	}
}

// Close stops every process and returns once they are gone. None starts afterwards.
func (s *Supervisor) Close() {
	s.mu.Lock()
	s.closed = true
	for _, p := range s.procs {
		p.stop()
	}
	s.mu.Unlock()
	s.quit()
	s.running.Wait()
	s.host.close()
}

// run is a process's life. It returns why that didn't begin, or ended by itself. stop ends stopped, as the end of
// killed does.
func (s *Supervisor) run(d adapter.Driver, how adapter.Descriptor, folder string, stopped, killed context.Context, stop func(), out reports) (why error) {
	select {
	case <-s.ready:
	case <-stopped.Done():
		return nil
	}
	a, err := s.launch(stopped, how, folder)
	if stopped.Err() != nil && err != nil {
		return nil
	}
	if err != nil {
		return err
	}

	type attached struct {
		instance adapter.Instance
		caps     model.Caps
		err      error
	}
	attach := make(chan attached, 1)
	go func() {
		i, caps, err := d.Attach(adapter.Process{Input: input{a.input, stop}, Output: a.output, Env: a.env}, out)
		attach <- attached{i, caps, err}
	}()
	var instance adapter.Instance
	itself := false // it ended, and nobody asked for that
	for up := true; up; {
		select {
		case x := <-attach:
			attach = nil
			if x.err != nil {
				if up, itself = false, errors.Is(x.err, io.EOF); !itself {
					why = x.err
				}
				break
			}
			// An agent may run under others, as Codex does under npm's node script. All of them do by now, and
			// what one started is still known by it when it has crashed.
			a.look()
			instance = x.instance
			out.Started(instance, x.caps)
		case <-a.exited:
			up, itself = false, true
		case <-stopped.Done():
			up = false
		}
	}
	s.host.end(a, killed.Done())
	if attach != nil {
		instance = (<-attach).instance
	}
	if instance != nil {
		instance.Close()
	}
	a.output.Close()
	if !itself || stopped.Err() != nil {
		return why
	}
	if <-a.exited; a.err != nil {
		return fmt.Errorf("%s ended by itself: %w", how.Command, a.err)
	}
	return fmt.Errorf("%s ended by itself", how.Command)
}

// launch starts an agent in folder, or in the person's home.
func (s *Supervisor) launch(ctx context.Context, how adapter.Descriptor, folder string) (*agent, error) {
	path, env, err := s.find(ctx, how)
	if err != nil {
		return nil, fmt.Errorf("the program %s wasn't found", how.Command)
	}
	if folder == "" {
		folder, err = os.UserHomeDir()
	} else if _, err = os.Stat(folder + "/."); errors.Is(err, os.ErrNotExist) { // else the program is said to be at fault
		err = fmt.Errorf("the folder %s is missing", folder)
	} else if err != nil { // it is a file, or may not be entered
		err = fmt.Errorf("the folder %s can't be used: %w", folder, errors.Unwrap(err))
	}
	if err = cmp.Or(err, ctx.Err()); err != nil {
		return nil, err
	}
	cmd := exec.Command(path, how.Args...)
	cmd.Dir, cmd.Env, cmd.Stderr = folder, append(env, "PWD="+folder), os.Stderr
	return s.host.launch(cmd, how.Late)
}

// launch starts cmd as a scope of its own, with pipes to talk to it. A late one starts once it is told the rest.
func (h *host) launch(cmd *exec.Cmd, late bool) (*agent, error) {
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Not cmd.StdoutPipe: Wait closes that one, with what the agent wrote last.
	ours, theirs, err := os.Pipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	cmd.Stdout = theirs
	sc, err := h.start(cmd, late)
	theirs.Close()
	if err != nil {
		input.Close()
		ours.Close()
		return nil, err
	}
	a := &agent{scope: sc, input: input, output: &output{file: ours}, env: cmd.Env, exited: make(chan struct{})}
	go func() {
		a.err = cmd.Wait()
		close(a.exited)
	}()
	return a, nil
}

// find returns the path of the command d names, and the environment it runs in. One that isn't there may
// have been installed since the environment was read.
func (s *Supervisor) find(ctx context.Context, d adapter.Descriptor) (path string, env []string, err error) {
	for again := false; ; again = true {
		s.mu.Lock()
		env = slices.DeleteFunc(slices.Clone(s.env), func(v string) bool {
			name, _, _ := strings.Cut(v, "=")
			return slices.Contains(d.Without, name)
		})
		env = append(env, d.Env...)
		s.mu.Unlock()
		if path, err = lookPath(d.Command, env); err == nil || again {
			return path, env, err
		}
		s.readEnvironment(ctx)
	}
}

// readEnvironment reads the environment that the person's shell sets up. launchd, which starts apps, has
// only a minimal PATH.
func (s *Supervisor) readEnvironment(ctx context.Context) {
	env, err := s.host.environment(ctx)
	if err != nil {
		log.Printf("the login shell's environment can't be read: %v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.env = env
}
