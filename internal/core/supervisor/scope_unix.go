//go:build darwin || linux

package supervisor

import (
	"errors"
	"io"
	"log"
	"os"
	"slices"
	"syscall"
	"time"
)

// proc is a process as the OS lists it. Zombies aren't listed.
type proc struct {
	pid     int
	id      uint64 // its own among all since the computer started, so a PID that is used again isn't mistaken for it
	version uint64 // the same, but another for each program that it becomes
	parent  uint64 // the id of the process that started it, or that was its parent when it became this program
	starter uint64 // the version of the process that started it
	session int    // the PID of the process that began its session
	stopped bool
}

// signal sends sig, unless the PID has become another's since p was listed. Nothing else here signals.
func (p proc) signal(sig syscall.Signal) {
	if now, err := identify(p.pid); err == nil && now.id == p.id {
		_ = syscall.Kill(p.pid, sig)
	}
}

// scope is an agent and everything that came of it. It knows:
//   - what a process in it started. That includes the commands of Codex and Claude Code, which are in
//     sessions of their own;
//   - every process of a session that one in it began, whoever its parent is or was: `server &` in a shell
//     that has exited. The agent itself is started in a new session for this.
//
// One goroutine uses it.
type scope struct {
	agent    uint64
	ids      map[uint64]bool // of every process ever found in it
	versions map[uint64]bool // and theirs. By one of the two, what a process started is known also once it has exited
	sessions map[int]uint64  // those begun in it: the PID and the id of who did
	found    []proc          // those that run, as last looked
	sure     bool            // that look can't have missed any
	others   map[int]bool    // the PIDs it saw that were something else's or had exited
	record   string          // the agent's in the daemon's records
}

func newScope(pid int, id uint64) *scope {
	return &scope{agent: id, ids: map[uint64]bool{id: true}, versions: map[uint64]bool{}, sessions: map[int]uint64{pid: id}}
}

// look finds the processes that are in the scope now.
func (s *scope) look() {
	all, gone, err := list()
	if err != nil {
		log.Print(err)
		s.sure = false
		return
	}
	s.find(all, gone)
}

// find does it from what list returned.
func (s *scope) find(all []proc, gone []int) {
	leaders := map[int]uint64{}
	for _, p := range all {
		if id, ok := s.sessions[p.pid]; ok && id != p.id {
			delete(s.sessions, p.pid) // a session keeps its number from being used, so it ended
		}
		if p.session == p.pid {
			leaders[p.pid] = p.id
		}
	}
	s.found = nil
	in := make([]bool, len(all))
	for grew := true; grew; {
		grew = false
		for i, p := range all {
			if in[i] || !s.owns(p, leaders) {
				continue
			}
			in[i], grew = true, true
			s.ids[p.id], s.versions[p.version] = true, true
			if p.session == p.pid {
				s.sessions[p.pid] = p.id
			}
			// Nobody but root can end what sudo runs.
			if !errors.Is(syscall.Kill(p.pid, 0), syscall.EPERM) {
				s.found = append(s.found, p)
			}
		}
	}
	// One that exited during the look may have been in the scope, and have started another after the look began.
	s.sure = !slices.ContainsFunc(gone, func(pid int) bool { return !s.others[pid] })
	s.others = map[int]bool{}
	for _, pid := range gone {
		s.others[pid] = true
	}
	for _, p := range all {
		s.others[p.pid] = !s.ids[p.id]
	}
}

// owns reports whether what is known so far leads to p. leaders are the processes that run and began a
// session.
func (s *scope) owns(p proc, leaders map[int]uint64) bool {
	if p.id|sameMoment < s.agent || p.pid == os.Getpid() {
		return false // it ran before the agent did, or the agent has started this daemon
	}
	if _, ok := s.sessions[p.session]; ok || s.ids[p.id] {
		return true
	}
	// A process can begin a session but not join one. So one in a session that something else leads isn't the
	// agent's, whoever seems to have started it. All apps are in launchd's.
	leader, runs := leaders[p.session]
	return (s.ids[p.parent] || s.versions[p.starter]) && p.session > 1 && (!runs || leader == p.id)
}

// empty reports whether nothing of the scope runs.
func (s *scope) empty() bool {
	s.look()
	return s.sure && len(s.found) == 0
}

// agentRuns reports whether the agent itself was among those last found.
func (s *scope) agentRuns() bool {
	for _, p := range s.found {
		if p.id == s.agent {
			return true
		}
	}
	return false
}

// poll is how often end looks whether a scope is gone.
const poll = 20 * time.Millisecond

// end ends the scope, whose agent's stdin is closed, and returns once nothing of it runs. The agent has its
// grace to finish unless hurry is closed. Then everything gets a SIGTERM and as long again, and what is left
// is killed. Each wait ends as soon as nothing needs it.
func (s *scope) end(hurry <-chan struct{}) {
	late := time.After(grace)
	for waits := true; waits; {
		s.look()
		if !s.agentRuns() {
			break // and nobody will tell the others to finish
		}
		select {
		case <-hurry:
			waits = false
		case <-late:
			waits = false
		case <-time.After(poll):
		}
	}
	// Once each: a second SIGTERM has many programs drop what the first had them finish.
	told := map[uint64]bool{}
	for start := time.Now(); time.Since(start) < grace; time.Sleep(poll) {
		if s.empty() {
			return
		}
		for _, p := range s.found {
			if !told[p.id] {
				told[p.id] = true
				p.signal(syscall.SIGTERM)
			}
		}
	}
	// On Linux, a process that is killed while it starts another leaves one that nothing leads to. So all are
	// stopped first, until a look finds no other: then none can start any.
	killed := map[uint64]bool{}
	start := time.Now()
	for last := start; !s.empty(); time.Sleep(time.Millisecond) {
		moving := false
		for _, p := range s.found {
			if !p.stopped && !killed[p.id] {
				moving = true
				p.signal(syscall.SIGSTOP)
			}
		}
		if moving && time.Since(start) < time.Second { // else one doesn't stop, or they multiply faster
			continue
		}
		for _, p := range s.found {
			if !killed[p.id] {
				killed[p.id], last = true, time.Now()
				p.signal(syscall.SIGKILL)
			}
		}
		if time.Since(last) > grace {
			// They hang in the OS, on a disk that is gone for example, and die before they do anything else.
			log.Printf("%d killed processes don't exit", len(s.found))
			return
		}
	}
}

// output is an agent's stdout. It ends when its scope has ended, also if a process that the agent
// daemonized still has it open.
type output struct {
	file *os.File
	over bool
	left int // to read once it is over
}

func (o *output) Read(p []byte) (n int, err error) {
	if !o.over {
		n, err = o.file.Read(p)
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return n, err
		}
		o.over, o.left = true, 1<<20            // more than a pipe holds
		_ = o.file.SetReadDeadline(time.Time{}) // which raw.Read heeds too
	}
	raw, err := o.file.SyscallConn()
	if err != nil {
		return 0, err
	}
	p = p[:min(len(p), o.left)]
	failed := raw.Read(func(fd uintptr) bool {
		n, err = syscall.Read(int(fd), p) // which doesn't wait
		return true
	})
	if failed != nil || err != nil || n == 0 {
		return 0, io.EOF
	}
	o.left -= n
	return n, nil
}

// end has reads end once they have had what is in the pipe.
func (o *output) end() { _ = o.file.SetReadDeadline(time.Now()) }

func (o *output) Close() { o.file.Close() }
