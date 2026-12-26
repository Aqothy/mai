//go:build darwin || linux

package supervisor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
)

// host has agents end when the daemon does, also by SIGKILL. A second process, the reaper, waits for the
// end of a pipe that only the daemon holds open, and then ends every agent in the daemon's records. An agent
// is in them before it runs: it is started by a trampoline, which adds itself and then becomes the agent. If the
// reaper was faster, the records are gone, and the trampoline gives up.
type host struct {
	self    string
	shell   string   // the person's
	boot    string   // this start of the computer
	records string   // a folder with a file for each agent, from before it runs until its scope has ended
	lock    *os.File // on the records, as long as this daemon lives
	alive   *os.File // the pipe
	reaper  *exec.Cmd
}

func newHost(dir, shell string) (*host, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	boot, err := bootID()
	if err != nil {
		return nil, err
	}
	own, err := identify(os.Getpid())
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.Abs(dir); err != nil { // agents start in other folders
		return nil, err
	}
	records := filepath.Join(dir, fmt.Sprintf(recordsName, own.id, own.version, boot))
	if err := os.MkdirAll(records, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.Open(records)
	if err != nil {
		return nil, err
	}
	// The OS lets go of it when the daemon ends.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, err
	}
	r, alive, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	reaper := exec.Command(self, "reaper", records)
	reaper.Stdin = r
	reaper.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // so a closed terminal doesn't end it
	if err := reaper.Start(); err != nil {
		return nil, err
	}
	return &host{self: self, shell: shell, boot: boot, records: records, lock: lock, alive: alive, reaper: reaper}, nil
}

// close is for when no agent runs anymore.
func (h *host) close() {
	os.RemoveAll(h.records)
	h.lock.Close()
	h.alive.Close()
	_ = h.reaper.Wait()
}

// start starts cmd through the trampoline, in a session of its own. That also keeps it from a terminal the
// daemon was started in, where it would hang on reading a password. Zed starts its agents so too
// (set_pre_exec_to_start_new_session). The trampoline of a late one waits for the rest.
func (h *host) start(cmd *exec.Cmd, late bool) (*scope, error) {
	cmd.Args = append([]string{h.self, "trampoline", h.records, strconv.FormatBool(late), cmd.Path}, cmd.Args...)
	cmd.Path = h.self
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	p, err := identify(pid) // nobody has waited for it yet, so the PID is still its own
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	s := newScope(pid, p.id)
	s.record = recordName(pid, p.id)
	return s, nil
}

// end ends a's scope, and then its output.
func (h *host) end(a *agent, hurry <-chan struct{}) {
	a.look() // while the agent runs: some of what came of it may be known only by it
	a.input.Close()
	a.end(hurry)
	os.Remove(filepath.Join(h.records, a.record))
	a.output.end()
}

// recordsName is the name of a daemon's records, from its id and version and the start of the computer.
const recordsName = "agents.%d.%d.%s"

// recordName is the name of an agent's file in the records, which is empty: so no record is ever half written,
// and dropping one needs no space on the disk.
func recordName(pid int, id uint64) string { return fmt.Sprintf("%d.%d", pid, id) }

// sweep ends what daemons that were killed left running, where their reaper was killed too, and drops their
// records.
func (h *host) sweep() {
	dir := filepath.Dir(h.records)
	files, err := os.ReadDir(dir)
	if err != nil {
		log.Print(err)
	}
	for _, file := range files {
		var boot string
		if n, _ := fmt.Sscanf(file.Name(), recordsName, new(uint64), new(uint64), &boot); n != 3 {
			continue
		}
		records := filepath.Join(dir, file.Name())
		if boot != h.boot { // nothing of that runs anymore
			os.RemoveAll(records)
			continue
		}
		lock, err := os.Open(records)
		if err != nil {
			log.Print(err)
			continue
		}
		// Else its daemon lives, or is this one.
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			if err := clean(records, false); err != nil && !errors.Is(err, fs.ErrNotExist) { // its reaper runs
				log.Print(err)
			}
		}
		lock.Close()
	}
}

// clean ends the agents in the records of a daemon that is gone, and drops the records. justNow says that it
// went a moment ago.
func clean(records string, justNow bool) error {
	var daemon proc
	if _, err := fmt.Sscanf(filepath.Base(records), recordsName, &daemon.id, &daemon.version, new(string)); err != nil {
		return err
	}
	for {
		files, err := os.ReadDir(records)
		if err != nil {
			return err
		}
		all, _, err := list()
		if err != nil {
			return err
		}
		var ends sync.WaitGroup
		for _, file := range files {
			if s := recorded(file.Name(), daemon, justNow, all); s != nil {
				ends.Go(func() { s.end(nil) })
			}
		}
		ends.Wait()
		for _, file := range files {
			if err := os.RemoveAll(filepath.Join(records, file.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(records); !errors.Is(err, syscall.ENOTEMPTY) {
			return err
		}
		// The daemon died while it started one more, which has added itself meanwhile.
	}
}

// recorded returns the scope of the agent that a record names, or nil if that can't be one of the daemon's:
// a wrong record must not end anything else. all is what runs now.
func recorded(record string, daemon proc, justNow bool, all []proc) *scope {
	var pid int
	var id uint64
	if _, err := fmt.Sscanf(record, "%d.%d", &pid, &id); err != nil || record != recordName(pid, id) || pid <= 1 || id|sameMoment < daemon.id {
		return nil
	}
	s := newScope(pid, id)
	i := slices.IndexFunc(all, func(p proc) bool { return p.id == id })
	switch {
	case i >= 0 && (all[i].pid != pid || !all[i].agentOf(daemon.version)):
		return nil
	case i < 0 && !justNow:
		clear(s.sessions) // it may have exited long ago, and its PID be another's since. Its id never is.
	}
	return s
}

// Reexec has to be the first thing main does: maiD's own program is also the trampoline and the reaper.
func Reexec() {
	if len(os.Args) < 3 {
		return
	}
	switch os.Args[1] {
	case "trampoline":
		err := trampoline(os.Args[2], os.Args[3] == "true", os.Args[4], os.Args[5:])
		if errors.Is(err, io.EOF) { // it was ended first
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "%s can't start: %v\n", os.Args[4], err)
		os.Exit(127)
	case "reaper":
		if err := reap(os.Args[2]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// trampoline adds this process to the records and becomes the agent, which keeps its PID and id.
func trampoline(records string, late bool, path string, argv []string) error {
	own, err := identify(os.Getpid())
	if err != nil {
		return err
	}
	// This fails if the folder is gone.
	if err := os.WriteFile(filepath.Join(records, recordName(own.pid, own.id)), nil, 0o600); err != nil {
		return err
	}
	if !late {
		return syscall.Exec(path, argv, os.Environ())
	}
	// No byte more than that line: the next one is the agent's.
	var line []byte
	for next := make([]byte, 1); next[0] != '\n'; line = append(line, next[0]) {
		if _, err := io.ReadFull(os.Stdin, next); err != nil {
			return err
		}
	}
	var rest adapter.Rest
	if err := json.Unmarshal(line, &rest); err != nil {
		return err
	}
	for _, v := range rest.Env {
		name, value, _ := strings.Cut(v, "=")
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return syscall.Exec(path, append(argv, rest.Args...), os.Environ())
}

// reap ends the agents in the records once the daemon is gone.
func reap(records string) error {
	// `pkill maiD` is for the daemon.
	signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	_, _ = io.Copy(io.Discard, os.Stdin)
	return clean(records, true)
}

// mark is around the environment in what the shell prints: what it runs at its start may print too.
const mark = "=== maiD reads the environment ==="

// environment returns the environment that the person's shell has in a terminal: their PATH is often set
// only for an interactive one. Zed and VS Code ask it the same way.
func (h *host) environment(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.Command(h.shell, "-l", "-i", "-c", fmt.Sprintf("echo '%s'; /usr/bin/env -0; echo '%[1]s'", mark))
	cmd.Dir, _ = os.UserHomeDir()
	a, err := h.launch(cmd, false)
	if err != nil {
		return nil, err
	}
	defer a.output.Close()
	defer h.end(a, ctx.Done())
	defer context.AfterFunc(ctx, a.output.end)()
	a.input.Close()
	// Not to the end: what the shell started in the background may keep that open.
	var out []byte
	for buf := make([]byte, 1<<16); bytes.Count(out, []byte(mark)) < 2; {
		n, err := a.output.Read(buf)
		if out = append(out, buf[:n]...); err != nil {
			return nil, fmt.Errorf("%s: %w", h.shell, cmp.Or(ctx.Err(), errors.New("it didn't print it")))
		}
	}
	_, out, _ = bytes.Cut(out, []byte(mark+"\n"))
	out, _, _ = bytes.Cut(out, []byte("\x00"+mark))
	return strings.Split(string(out), "\x00"), nil
}

// lookPath finds name in the PATH that env has.
func lookPath(name string, env []string) (string, error) {
	if filepath.IsAbs(name) {
		return exec.LookPath(name)
	}
	path := ""
	for _, v := range env {
		if dirs, ok := strings.CutPrefix(v, "PATH="); ok {
			path = dirs
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if found, err := exec.LookPath(filepath.Join(dir, name)); err == nil && filepath.IsAbs(found) {
			return found, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}
