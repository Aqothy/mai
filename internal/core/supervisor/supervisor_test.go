//go:build darwin || linux

package supervisor

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// room is how much longer than it should something may take on a busy computer.
const room = 20 * time.Second

func init() { grace = 2 * time.Second } // also in the reapers and daemons that this binary is

// TestMain is also what the agents' scripts run as $HELPER, and the daemons that get killed.
func TestMain(m *testing.M) {
	Reexec()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "setsid": // runs the rest in a session of its own
			if _, err := syscall.Setsid(); err != nil {
				os.Exit(3)
			}
			path, _ := exec.LookPath(os.Args[2])
			_ = syscall.Exec(path, os.Args[2:], os.Environ())
			os.Exit(3)
		case "migrate": // starts itself anew and exits, over and over
			_ = syscall.Exec("/bin/sh", []string{"sh", "-c", `trap "" TERM; "$HELPER" migrated "$0" &`, os.Args[2]}, os.Environ())
			os.Exit(3)
		case "migrated":
			signal.Ignore(syscall.SIGTERM)
			time.Sleep(2 * time.Millisecond)
			_ = syscall.Exec(os.Args[0], []string{os.Args[0], "migrate", os.Args[2]}, os.Environ())
			os.Exit(3)
		case "daemon":
			daemon(os.Args[2], os.Args[3])
		}
	}
	home, err := os.MkdirTemp("", "supervisor")
	if err != nil {
		panic(err)
	}
	for name, value := range map[string]string{"HOME": home, "SHELL": "/bin/sh", "HELPER": self()} {
		_ = os.Setenv(name, value)
	}
	_ = flag.Set("test.parallel", "16") // they mostly wait
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

func self() string {
	path, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return path
}

// daemon starts an agent that runs script, and says how that goes. It ends by being killed.
func daemon(dir, script string) {
	s, err := New(dir, map[string]adapter.Driver{"sh": sh{}})
	if err != nil {
		panic(err)
	}
	<-s.ready
	fmt.Println("reaper", s.host.reaper.Process.Pid)
	h := &heard{over: make(chan struct{}), started: func(a *chat) { fmt.Println("started", a.pid) }}
	s.start(0, 1, sh{}, script, "", h)
	select {}
}

// sh is an adapter for scripts. One says "ready" and its PID once it is.
type sh struct{}

func (sh) Describe(settings string) adapter.Descriptor {
	return adapter.Descriptor{Command: "sh", Args: []string{"-c", settings}}
}

func (sh) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	lines := bufio.NewReader(p.Output)
	c := &chat{process: p, lines: lines}
	line := ""
	for !strings.HasPrefix(line, "ready") {
		var err error
		if line, err = lines.ReadString('\n'); err != nil {
			return nil, model.Caps{}, err
		}
	}
	if _, err := fmt.Sscanf(line, "ready %d", &c.pid); err != nil {
		return nil, model.Caps{}, fmt.Errorf("it said %q", line)
	}
	return c, model.Caps{Steer: true}, nil
}

// chat is a script that runs.
type chat struct {
	process adapter.Process
	lines   *bufio.Reader
	pid     int
	closed  bool
	said    string // all it said after it was ready
	err     error
}

func (c *chat) Submit(adapter.Command) {}
func (c *chat) Close() {
	rest, err := io.ReadAll(c.lines)
	c.said, c.err, c.closed = string(rest), err, true
}

// heard is what a supervisor reports of a process.
type heard struct {
	started func(*chat)
	over    chan struct{}

	mu   sync.Mutex
	chat *chat
	told []string
	why  string // it ended
}

func (h *heard) Emit(adapter.Event) {}

func (h *heard) Started(i adapter.Instance, caps model.Caps) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.chat = i.(*chat)
	h.told = append(h.told, "started")
	h.started(h.chat)
}

func (h *heard) Exited(why string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.why = why
	if h.told = append(h.told, "exited"); len(h.told) < 3 && (h.chat == nil || h.chat.closed) {
		close(h.over) // else the test hangs there, or it panics
	}
}

// running returns what runs with mark in its command, as ps sees it: the commands, by PID.
func running(t *testing.T, mark string) map[int]string {
	t.Helper()
	out, err := exec.Command("ps", "-axww", "-o", "pid=,stat=,command=").Output()
	if err != nil {
		t.Fatal(err)
	}
	found := map[int]string{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if pid, _ := strconv.Atoi(f[0]); strings.Contains(line, mark) && !strings.HasPrefix(f[1], "Z") {
			found[pid] = strings.Join(f[2:], " ")
		}
	}
	return found
}

// left returns how many run with mark, also if they keep starting themselves anew, which hides one from ps at
// times.
func left(t *testing.T, mark string) (n int) {
	t.Helper()
	for range 3 {
		n = max(n, len(running(t, mark)))
	}
	return n
}

// newMark makes up a number that only one test's processes have in their commands. What still runs with it
// when the test ends is killed.
func newMark(t *testing.T) string {
	mark := strconv.Itoa(100_000_000 + rand.IntN(900_000_000))
	t.Cleanup(func() {
		eventually(t, room, "cleaned up", func() bool {
			left := running(t, mark)
			for pid := range left {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			return len(left) == 0
		})
	})
	return mark
}

func eventually(t *testing.T, within time.Duration, what string, is func() bool) {
	t.Helper()
	for start := time.Now(); !is(); time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > within {
			t.Fatalf("after %v, not %s", within, what)
		}
	}
}

// settled waits until as many children run. Each is still its parent's program at first.
func settled(t *testing.T, mark string, children int) {
	t.Helper()
	eventually(t, room, fmt.Sprintf("%d children", children), func() bool {
		n := 0
		for _, command := range running(t, mark) {
			if strings.HasPrefix(command, "sleep 300.") {
				n++
			}
		}
		return n >= children
	})
}

func newTest(t *testing.T) *Supervisor {
	t.Helper()
	s, err := New(t.TempDir(), map[string]adapter.Driver{"sh": sh{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// begin starts script and returns once it is ready.
func begin(t *testing.T, s *Supervisor, slot int, script string) *heard {
	t.Helper()
	up := make(chan struct{})
	h := &heard{over: make(chan struct{}), started: func(*chat) { close(up) }}
	s.start(slot, 1, sh{}, script, "", h)
	select {
	case <-up:
	case <-h.over:
		t.Fatal("it didn't start")
	case <-time.After(room):
		t.Fatal("it isn't ready")
	}
	return h
}

// ends waits for the process to be over, and returns how long that took.
func (h *heard) ends(t *testing.T, within time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	select {
	case <-h.over:
	case <-time.After(within + room):
		t.Fatalf("not over after %v", within+room)
	}
	if !slices.Equal(h.told, []string{"started", "exited"}) {
		t.Errorf("it is reported to have %q", h.told)
	}
	return time.Since(start)
}

// scripts are agents. MARK is a number of their own.
var scripts = []struct {
	name, script string
	children     int // how many it has, before anything is done to it
	stop, kill   int // how many graces that may take
	stays        int // how many of the children it daemonized, which outlive it
	// alone says that nothing leads to what is left once the agent has exited, so only the reaper finds it, at
	// once after the daemon's death.
	alone bool
}{
	{name: "that does as it is told", children: 2, script: `sleep 300.MARK & sleep 300.MARK & echo ready $$; cat; kill %1 %2`},
	{name: "that leaves its children", children: 2, script: `sleep 300.MARK & sleep 300.MARK & echo ready $$; cat`},
	{name: "whose commands have sessions of their own, as Codex's do", children: 3, script: `
		"$HELPER" setsid sleep 300.MARK & "$HELPER" setsid sh -c "sleep 300.MARK & sleep 300.MARK & wait" & echo ready $$; cat`},
	{name: "with a child that lost its parent", children: 1, script: `(sleep 300.MARK &); echo ready $$; cat`, alone: true},
	{name: "with a job of a shell that is gone", children: 1, script: `sh -c 'set -m; sleep 300.MARK & exit' 2>/dev/null; echo ready $$; cat`, alone: true},
	{name: "that only listens to SIGTERM", script: `trap 'exit' TERM; echo ready $$; while :; do sleep 0.05; : MARK; done`, stop: 1},
	{name: "that listens to nothing", children: 1, script: `trap '' TERM; sleep 300.MARK & echo ready $$; while :; do sleep 0.05; done`,
		stop: 2, kill: 1},
	{name: "whose command listens to nothing", children: 1, script: `"$HELPER" setsid sh -c 'trap "" TERM; sleep 300.MARK; sleep 300.MARK' & echo ready $$; cat`,
		stop: 1, kill: 1},
	{name: "that hangs, stopped", children: 1, script: `sleep 300.MARK & echo ready $$; kill -STOP $$`, stop: 2, kill: 1},
	{name: "with something that keeps starting itself anew", script: `"$HELPER" migrate MARK & echo ready $$; cat`,
		stop: 1, kill: 1, alone: true},
	{name: "that starts more when it is told to stop", script: `
		trap 'sleep 300.MARK & exit' TERM; echo ready $$; while :; do sleep 0.05; done`, stop: 1},
	{name: "that daemonizes", children: 1, script: `sh -c '"$HELPER" setsid sleep 300.MARK & sleep 0.5'; echo ready $$; cat`, stays: 1},
}

// However an agent's process ends, everything it started is gone when that is reported, once, and in time.
func TestEnds(t *testing.T) {
	t.Parallel()
	for _, x := range scripts {
		hows := []string{"stop", "crash"}
		if !testing.Short() {
			hows = append(hows, "kill")
			if x.stop == 2 { // these are stops too, so the agents that hang will do
				hows = append(hows, "release", "close")
			}
		}
		for _, how := range hows {
			t.Run(x.name+"/"+how, func(t *testing.T) {
				t.Parallel()
				mark := newMark(t)
				s := newTest(t)
				h := begin(t, s, 0, strings.ReplaceAll(x.script, "MARK", mark))
				if how != "crash" { // which may well be while it starts something
					settled(t, mark, x.children)
				}
				limit := x.kill
				switch how {
				case "stop":
					limit = x.stop
					s.Stop(0, 1)
					s.Stop(0, 1)
				case "release": // as an adapter does it
					limit = x.stop
					h.chat.process.Input.Close()
				case "kill":
					s.Kill(0, 1)
					s.Kill(0, 1)
				case "crash":
					if err := syscall.Kill(h.chat.pid, syscall.SIGKILL); err != nil {
						t.Fatal(err)
					}
				case "close":
					s.Close()
					select {
					case <-h.over:
					default:
						t.Error("Close returns before it is over")
					}
				}
				took := h.ends(t, time.Duration(limit)*grace)
				if n := left(t, mark); n != x.stays {
					t.Errorf("%d processes are left, want %d", n, x.stays)
				}
				if h.chat.err != nil {
					t.Errorf("its output ends with %v", h.chat.err)
				}
				if by := strings.HasPrefix(h.why, "sh ended by itself: signal: killed"); by != (how == "crash") || !by && h.why != "" {
					t.Errorf("it is said to have ended as %q", h.why)
				}
				t.Logf("took %v", took.Round(time.Millisecond))
			})
		}
	}
}

// What an agent started is known also if it ran under another program, as Codex does under npm's, and crashed.
func TestWrapped(t *testing.T) {
	t.Parallel()
	mark := newMark(t)
	h := begin(t, newTest(t), 0, `sh -c '"$HELPER" setsid sleep 300.`+mark+` & echo ready $$; cat'; exit`)
	settled(t, mark, 1)
	if err := syscall.Kill(h.chat.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	h.ends(t, 0)
	if n := left(t, mark); n != 0 {
		t.Errorf("%d processes are left", n)
	}
}

// killed starts a daemon that is to be killed, in dir, and returns it with its reaper's PID.
func killed(t *testing.T, dir, script string) (d *exec.Cmd, reaper int, out *bufio.Reader) {
	t.Helper()
	d = exec.Command(self(), "daemon", dir, script)
	d.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	d.Stderr = os.Stderr
	pipe, err := d.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.Process.Kill()
		_ = d.Wait()
	})
	out = bufio.NewReader(pipe)
	if _, err := fmt.Fscanln(out, new(string), &reaper); err != nil {
		t.Fatal(err)
	}
	return d, reaper, out
}

func gone(p proc) bool {
	now, err := identify(p.pid)
	return err != nil || now.id != p.id
}

// However the daemon dies, its agents and what they started die too: at the reaper's hand, or if that is
// killed as well, at the next daemon's, before that starts any.
func TestDaemonDies(t *testing.T) {
	t.Parallel()
	for _, x := range scripts {
		for _, both := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reaper too=%v", x.name, both), func(t *testing.T) {
				if both && x.alone {
					t.Skip("the agent exits when the daemon does")
				}
				t.Parallel()
				mark, dir := newMark(t), t.TempDir()
				d, reaper, out := killed(t, dir, strings.ReplaceAll(x.script, "MARK", mark))
				if _, err := out.ReadString('\n'); err != nil {
					t.Fatal(err)
				}
				settled(t, mark, x.children)
				r, err := identify(reaper)
				if err != nil {
					t.Fatal(err)
				}
				// As pkill does: it isn't for the reaper.
				for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
					_ = syscall.Kill(reaper, sig)
				}
				if both {
					_ = syscall.Kill(reaper, syscall.SIGKILL)
				}
				// With what else would be of the terminal it was started in.
				if err := syscall.Kill(-d.Process.Pid, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
				_ = d.Wait()
				if both {
					next, err := New(dir, nil)
					if err != nil {
						t.Fatal(err)
					}
					defer next.Close()
					<-next.ready
				} else {
					eventually(t, time.Duration(x.stop)*grace+room, "the reaper done", func() bool { return gone(r) })
				}
				if n := left(t, mark); n != x.stays {
					t.Errorf("%d processes are left, want %d", n, x.stays)
				}
			})
		}
	}
}

// Nothing is left either when the daemon is killed at any moment of starting an agent.
func TestDaemonDiesStarting(t *testing.T) {
	t.Parallel()
	runs := 60
	if testing.Short() {
		runs = 10
	}
	for i := range runs {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			mark := newMark(t)
			d, reaper, _ := killed(t, t.TempDir(), `sleep 300.`+mark+` & sleep 300.`+mark+` & cat`)
			r, err := identify(reaper)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Duration(rand.IntN(25_000)) * time.Microsecond) // whichever moment that is
			_ = d.Process.Kill()
			_ = d.Wait()
			eventually(t, 2*grace+room, "the reaper done", func() bool { return gone(r) })
			if n := left(t, "300."+mark); n != 0 {
				t.Errorf("%d processes are left", n)
			}
		})
	}
}

// Another daemon that lives keeps its agents, also if it shares the folder.
func TestDaemonLives(t *testing.T) {
	t.Parallel()
	mark, dir := newMark(t), t.TempDir()
	_, _, out := killed(t, dir, `echo ready $$; : `+mark+`; cat`)
	if _, err := out.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	before := running(t, mark)
	next, err := New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-next.ready
	next.Close()
	if after := running(t, mark); len(after) != len(before) {
		t.Errorf("%d of %d processes are left", len(after), len(before))
	}
}

// What an agent writes last is read, though it exits at once, and also while something it daemonized has its
// stdout open.
func TestLastWords(t *testing.T) {
	t.Parallel()
	mark := newMark(t)
	s := newTest(t)
	h := begin(t, s, 0, `sh -c '"$HELPER" setsid sleep 300.`+mark+` & sleep 0.5'
		echo ready $$; cat >/dev/null; head -c 60000 /dev/zero | tr '\0' x; echo; echo bye`)
	s.Stop(0, 1)
	h.ends(t, grace)
	if len(h.chat.said) != 60005 || !strings.HasSuffix(h.chat.said, "x\nbye\n") {
		t.Errorf("%d bytes are read", len(h.chat.said))
	}
}

// One that never stops writing to it doesn't keep the agent's end from being reported.
func TestEndlessOutput(t *testing.T) {
	t.Parallel()
	mark, now := newMark(t), filepath.Join(t.TempDir(), "now")
	s := newTest(t)
	h := begin(t, s, 0, `sh -c '"$HELPER" setsid sh -c "until [ -e `+now+` ]; do sleep 0.01; done; echo `+mark+`; touch `+now+`2; exec yes `+mark+`" & sleep 0.5'
		echo ready $$; cat; touch `+now+`; until [ -e `+now+`2 ]; do sleep 0.01; done`)
	s.Stop(0, 1)
	h.ends(t, grace)
	if !strings.Contains(h.chat.said, mark) {
		t.Error("nothing of it is read")
	}
}

// Stopping one agent leaves everything else alone, and only its own generation can be stopped.
func TestOthers(t *testing.T) {
	t.Parallel()
	mark, other := newMark(t), newMark(t)
	s := newTest(t)
	a := begin(t, s, 0, `sleep 300.`+mark+` & echo ready $$; cat`)
	b := begin(t, s, 1, `sleep 300.`+other+` & echo ready $$; cat`)
	plain := exec.Command("sleep", "300."+other)
	if err := plain.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Process.Kill(); _ = plain.Wait() }()
	n := len(running(t, other))
	s.Stop(0, 2)
	s.Kill(0, 2)
	s.Kill(7, 1)
	select {
	case <-a.over:
		t.Fatal("another generation is stopped")
	case <-time.After(100 * time.Millisecond):
	}
	s.Kill(0, 1)
	a.ends(t, 0)
	if got := len(running(t, other)); got != n {
		t.Errorf("%d of %d others are left", got, n)
	}
	s.Stop(1, 1)
	b.ends(t, 0)
}

// A Force stop doesn't wait for the grace that a stop before it gave.
func TestKillWhileStopping(t *testing.T) {
	t.Parallel()
	mark := newMark(t)
	s := newTest(t)
	h := begin(t, s, 0, `trap 'exit' TERM; echo ready $$; while :; do sleep 0.05; : `+mark+`; done`)
	s.Stop(0, 1)
	start := time.Now()
	s.Kill(0, 1)
	h.ends(t, 0)
	if took := time.Since(start); took > grace {
		t.Errorf("it took %v", took)
	}
}

// SIGTERM comes once: at a second one many programs quit without finishing.
func TestToldOnce(t *testing.T) {
	t.Parallel()
	s := newTest(t)
	h := begin(t, s, 0, `trap 'echo told; end=1' TERM; echo ready $$; while [ -z "$end" ]; do sleep 0.05; done; for i in 1 2 3 4 5 6; do sleep 0.05; done`)
	s.Kill(0, 1)
	h.ends(t, grace)
	if h.chat.said != "told\n" {
		t.Errorf("it says %q", h.chat.said)
	}
}

// One that is ended before it runs, that can't run or that never answers has an end all the same, and isn't
// said to have started. What a person hears of that says what to do about it, and nothing if they wanted it.
func TestNoStart(t *testing.T) {
	t.Parallel()
	s := newTest(t)
	file := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(file, []byte("no program"), 0o700); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(t.TempDir(), "closed")
	if err := os.Mkdir(closed, 0o600); err != nil {
		t.Fatal(err)
	}
	mark := newMark(t)
	for name, x := range map[string]struct {
		d      adapter.Driver
		script string
		folder string
		do     func(slot int, gen model.Gen)
		why    string
	}{
		"killed at once":  {d: sh{}, script: "echo ready $$; cat", do: s.Kill},
		"stopped at once": {d: sh{}, script: "echo ready $$; cat", do: s.Stop},
		"no answer, killed": {d: sh{}, script: "sleep 300." + mark, do: func(slot int, gen model.Gen) {
			eventually(t, room, "running", func() bool { return len(running(t, "300."+mark)) > 0 })
			s.Kill(slot, gen)
		}},
		"a strange answer":  {d: sh{}, script: "echo ready or not; sleep 300." + mark, why: `it said "ready or not\n"`},
		"no such command":   {d: other("no-such-agent"), why: "the program no-such-agent wasn't found"},
		"not a program":     {d: other(file), why: file + " ended by itself: exit status 127"},
		"no such folder":    {d: sh{}, script: "echo ready $$; cat", folder: "/no/such/folder", why: "the folder /no/such/folder is missing"},
		"a file as folder":  {d: sh{}, folder: file, why: "the folder " + file + " can't be used: not a directory"},
		"a closed folder":   {d: sh{}, folder: closed, why: "the folder " + closed + " can't be used: permission denied"},
		"exits immediately": {d: other("true"), why: "true ended by itself"},
		"fails":             {d: sh{}, script: "exit 3", why: "sh ended by itself: exit status 3"},
		"no such provider":  {why: "maiD has no adapter for it"},
	} {
		t.Run(name, func(t *testing.T) {
			h := &heard{over: make(chan struct{}), started: func(*chat) { t.Error("it has started") }}
			s.start(9, 1, x.d, x.script, x.folder, h)
			if x.do != nil {
				x.do(9, 1)
			}
			select {
			case <-h.over:
			case <-time.After(3*grace + room):
				t.Fatal("it isn't over")
			}
			if h.why != x.why {
				t.Errorf("it is said to have ended as %q, want %q", h.why, x.why)
			}
			if n := left(t, "300."+mark); n != 0 {
				t.Errorf("%d processes are left", n)
			}
		})
	}
	s.Stop(8, 0) // there never was one
	s.Kill(8, 0)
	s.Close()
	h := &heard{over: make(chan struct{})}
	s.start(9, 2, sh{}, "echo ready $$; cat", "", h)
	<-h.over
}

// One that ends just as it is stopped has done what it was to.
func TestStoppedAsItEnds(t *testing.T) {
	t.Parallel()
	s := newTest(t)
	for range 10 { // which of the two is seen first is up to chance
		h := &heard{over: make(chan struct{})}
		h.started = func(c *chat) {
			s.Stop(0, 1)
			eventually(t, room, "gone", func() bool { return syscall.Kill(c.pid, syscall.SIGKILL) != nil })
		}
		s.start(0, 1, sh{}, "echo ready $$; cat", "", h)
		<-h.over
		if h.why != "" {
			t.Fatalf("it is said to have ended as %q", h.why)
		}
	}
}

// other runs a command that isn't a script.
type other string

func (o other) Describe(string) adapter.Descriptor { return adapter.Descriptor{Command: string(o)} }
func (o other) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	return sh{}.Attach(p, out)
}

// An agent runs in its folder, or else in the person's home, away from any terminal, with the environment
// that its adapter adds to theirs.
func TestWhere(t *testing.T) {
	t.Parallel()
	s := newTest(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{folder: folder, "": home} {
		up := make(chan struct{})
		h := &heard{over: make(chan struct{}), started: func(*chat) { close(up) }}
		s.start(0, 1, sh{}, `echo ready $$; pwd -P; ls -di "$PWD" . | cut -d' ' -f1 | uniq | wc -l; (: </dev/tty) 2>/dev/null || echo no terminal; ls /dev/fd | wc -l; cat`, in, h)
		<-up
		s.Stop(0, 1)
		h.ends(t, 0)
		if got, want := strings.Fields(h.chat.said), []string{want, "1", "no", "terminal"}; !slices.Equal(got[:min(4, len(got))], want) {
			t.Errorf("in %q it says %q, want %q", in, got, want)
		}
	}
}

// late is an agent that says what it was started with, and then all that it is sent. Its adapter starts it with rest,
// or not at all.
type late struct{ rest *adapter.Rest }

func (late) Describe(string) adapter.Descriptor {
	return adapter.Descriptor{Command: "sh", Args: []string{"-c", `echo ready $$; for a; do echo "<$a>"; done; echo "$SOONER-$LATER-${HELPER-none}"; cat`, "sh", "first"},
		Env: []string{"SOONER=3", "LATER=4"}, Without: []string{"HELPER", "NO_SUCH"}, Late: true}
}

func (d late) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	if d.rest == nil {
		return &chat{process: p, lines: bufio.NewReader(p.Output)}, model.Caps{}, nil
	}
	if err := p.Start(*d.rest); err != nil {
		return nil, model.Caps{}, err
	}
	if _, err := io.WriteString(p.Input, "and\nthis\n"); err != nil {
		return nil, model.Caps{}, err
	}
	return sh{}.Attach(p, out)
}

// An agent that starts late gets each argument and variable as it is, and all that is sent to it after them. A variable
// that it isn't to have is gone, and its adapter knows what it has.
func TestLate(t *testing.T) {
	t.Parallel()
	s := newTest(t)
	up := make(chan struct{})
	h := &heard{over: make(chan struct{}), started: func(*chat) { close(up) }}
	s.start(0, 1, late{&adapter.Rest{Args: []string{"two words", "日本\n'\"$HOME", ""}, Env: []string{"LATER=5"}}}, "", "", h)
	<-up
	has := map[string]string{}
	for _, v := range h.chat.process.Env {
		name, value, _ := strings.Cut(v, "=")
		has[name] = value
	}
	if _, ok := has["HELPER"]; ok || has["SOONER"] != "3" || has["PATH"] == "" || has["PWD"] == "" {
		t.Errorf("its adapter is told %q", h.chat.process.Env)
	}
	s.Stop(0, 1)
	h.ends(t, 0)
	if want := "<first>\n<two words>\n<日本\n'\"$HOME>\n<>\n3-5-none\nand\nthis\n"; h.chat.said != want {
		t.Errorf("it says %q, want %q", h.chat.said, want)
	}

	for name, end := range map[string]func(){
		"stopped": func() { s.Stop(1, 1) },
		"killed":  func() { s.Kill(1, 1) },
	} {
		up := make(chan struct{})
		h := &heard{over: make(chan struct{}), started: func(*chat) { close(up) }}
		s.start(1, 1, late{}, "", "", h)
		<-up
		end()
		// By the grace it would be ended with SIGTERM.
		if took := h.ends(t, 0); took >= grace || h.chat.said != "" {
			t.Errorf("%s before it began, it took %v and said %q", name, took, h.chat.said)
		}
	}
}

// A PID or a session's number that is used again isn't mistaken for the agent's, and what it started is known
// once it is gone.
func TestFind(t *testing.T) {
	names := func(s *scope, all ...proc) (out []uint64) {
		s.find(all, nil)
		for _, p := range s.found {
			out = append(out, p.id/n)
		}
		slices.Sort(out)
		return out
	}
	// None of these PIDs can be signalled, which only drops what is root's.
	const agent, child, orphan = 1 << 30, 1<<30 + 1, 1<<30 + 2
	s := newScope(agent, 7*n)
	all := []proc{
		{pid: orphan, id: 9 * n, version: 19, parent: 6 * n, starter: 16, session: agent},
		{pid: child, id: 8 * n, version: 18, parent: 7 * n, starter: 7, session: child},
		{pid: agent, id: 7 * n, version: 17, parent: 1, starter: 5, session: agent},
	}
	for _, x := range []struct {
		what string
		all  []proc
		want []uint64
	}{
		{"all", all, []uint64{7, 8, 9}},
		{"what the agent and the child have started before they exited", []proc{
			all[0],
			{pid: 1 << 29, id: 10 * n, version: 20, parent: 8 * n, starter: 28, session: 1 << 29},
			{pid: 1<<29 + 1, id: 11 * n, version: 21, parent: 1, starter: 17, session: 1<<29 + 1},
			{pid: 1<<29 + 2, id: 12 * n, version: 22, parent: 1, starter: 29, session: 1<<29 + 2},
		}, []uint64{9, 10, 11}},
		{"another with the agent's PID", []proc{
			{pid: agent, id: 100 * n, version: 200, parent: 1, starter: 1, session: agent},
			{pid: child, id: 101 * n, version: 201, parent: 100 * n, starter: 200, session: agent},
		}, nil},
	} {
		if got := names(s, x.all...); !slices.Equal(got, x.want) {
			t.Errorf("%s: found %d, want %d", x.what, got, x.want)
		}
	}
}

// A look that finds nothing isn't sure of it if a process exited meanwhile that may have been the agent's.
func TestSure(t *testing.T) {
	const agent, other, zombie = 1 << 30, 1<<30 + 1, 1<<30 + 2
	s := newScope(agent, 7*n)
	theirs := proc{pid: other, id: 5 * n, parent: 1, session: other}
	for _, x := range []struct {
		what string
		all  []proc
		gone []int
		want bool
	}{
		{"one exits", []proc{theirs, {pid: agent, id: 7 * n, parent: 1, session: agent}}, []int{zombie}, false},
		{"the agent exits", []proc{theirs}, []int{zombie, agent}, false},
		{"both have long exited", []proc{theirs}, []int{agent, zombie}, true},
		{"another's exits", nil, []int{agent, zombie, other}, true},
		{"a new one exits", nil, []int{agent, zombie, other, other + 9}, false},
		{"none is left", nil, nil, true},
	} {
		if s.find(x.all, x.gone); s.sure != x.want {
			t.Errorf("%s: sure=%v", x.what, s.sure)
		}
	}
}

// n is a moment, as Linux counts it in an id.
const n = 1 << 22

// Whatever process a wrong record names, nothing is taken for the agent's that isn't.
func TestWrongRecords(t *testing.T) {
	daemon := proc{id: 400 * n, version: 400}
	// Its version is taken for the number of its id here.
	others := []proc{
		{pid: 350, id: 350, parent: 1, session: 1},             // an app that ran before the daemon
		{pid: 900, id: 900, parent: 1, session: 1},             // an app
		{pid: 901, id: 901, parent: 900, session: 1},           // that has a helper
		{pid: 910, id: 910, parent: 900, session: 910},         // a terminal's login
		{pid: 911, id: 911, parent: 910, session: 910},         // its shell
		{pid: 912, id: 912, parent: 890, session: 910},         // its job, whose parent is gone
		{pid: 913, id: 913, parent: 890, session: 1},           // an app's, whose parent is gone
		{pid: os.Getpid(), id: 920, parent: 890, session: 999}, // the daemon that reads it
		{pid: 360, id: 360, parent: 1, session: 360},           // a service that ran before
		{pid: 361, id: 361, parent: 360, session: 360},         // with a child
		{pid: 362, id: 362, parent: 120, session: 121},         // a job of a terminal that is closed
		{pid: 930, id: 930, parent: 1, session: 930},           // a service
		{pid: 931, id: 931, parent: 930, session: 931},         // and one that it has
		{pid: 940, id: 940, parent: 931, session: 930},         // and more of the first
	}
	for i := range others {
		p := &others[i]
		p.version, p.starter = p.id, p.parent
		if p.id *= n; p.parent > 1 {
			p.parent *= n
		}
	}
	records := []string{"", ".", "1", "1.", ".1", "x.1", "1.x", "1.1x", "-1.-1", "0.0", "1.0", "0.1", "1.1", "+1.1", "01.1",
		"99999999999999999999.1", "1.99999999999999999999", ".DS_Store"}
	for _, pid := range []int{-900, -1, 0, 1, 121, 890, os.Getpid()} {
		for _, id := range []uint64{0, 1, 120 * n, 360 * n, 890 * n} {
			records = append(records, recordName(pid, id))
		}
		for _, p := range others {
			records = append(records, recordName(pid, p.id), recordName(p.pid, uint64(pid)), recordName(p.pid, 890*n))
		}
	}
	for _, p := range others {
		for _, q := range others {
			records = append(records, recordName(p.pid, q.id))
		}
	}
	for _, record := range records {
		for _, justNow := range []bool{false, true} {
			s := recorded(record, daemon, justNow, others)
			if s == nil {
				continue
			}
			s.find(others, nil)
			for _, p := range others {
				if s.ids[p.id] {
					t.Errorf("record %q takes process %d", record, p.pid)
				}
			}
		}
	}

	agent := []proc{
		{pid: 800, id: 800 * n, version: 800, parent: 1, starter: 400, session: 800},
		{pid: 801, id: 801 * n, version: 801, parent: 800 * n, starter: 800, session: 801},
		{pid: 802, id: 802 * n, version: 802, parent: 799 * n, starter: 799, session: 800},
	}
	for _, x := range []struct {
		what    string
		runs    []proc
		justNow bool
		want    int
	}{
		{"it runs", agent, false, 3},
		{"it has exited just now", agent[1:], true, 2},
		{"it may have exited long ago", agent[1:], false, 1},
	} {
		all := slices.Concat(x.runs, others)
		if recorded(recordName(121, 800*n), daemon, x.justNow, agent) != nil {
			t.Errorf("a record is believed that has another PID")
		}
		s := recorded(recordName(800, 800*n), daemon, x.justNow, all)
		if s == nil {
			t.Fatalf("%s: the record isn't believed", x.what)
		}
		s.find(all, nil)
		found := 0
		for _, p := range all {
			if s.ids[p.id] {
				found++
			}
		}
		if found != x.want {
			t.Errorf("%s: %d processes are the agent's, want %d", x.what, found, x.want)
		}
	}
}

// Processes that a wrong record names are still there when the reaper and the next daemon have gone by it.
func TestStrangers(t *testing.T) {
	t.Parallel()
	mark, dir := newMark(t), t.TempDir()
	start := func(command string) proc {
		cmd := exec.Command("sh", "-c", command)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		p, err := identify(cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	boot, err := bootID()
	if err != nil {
		t.Fatal(err)
	}
	daemon := start(": it has exited")
	p := start("sleep 300." + mark + " & sleep 300." + mark + " & wait")
	settled(t, mark, 2)
	before := running(t, mark)
	records := filepath.Join(dir, fmt.Sprintf(recordsName, daemon.id, daemon.version, boot))
	write := func() {
		if err := os.MkdirAll(records, 0o700); err != nil {
			t.Fatal(err)
		}
		names := []string{"1.1", "0.0", "-1.1", "garbage", recordName(os.Getppid(), p.id), recordName(p.pid, p.id+1<<40)}
		for pid := range before {
			p, err := identify(pid)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, recordName(pid, p.id))
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(records, name), []byte("anything"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	proc{pid: p.pid, id: p.id + 1}.signal(syscall.SIGKILL)
	write()
	if out, err := exec.Command(self(), "reaper", records).CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
	write()
	s, err := New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-s.ready
	s.Close()
	if after := running(t, mark); len(after) != len(before) {
		t.Errorf("%d of %d are left", len(after), len(before))
	}
	if _, err := os.Stat(records); err == nil {
		t.Error("the records are still there")
	}
}

// The commands of an agent are found where the person's shell has them, whatever else that prints or starts,
// also if they are installed only later. A shell that hangs doesn't keep agents from starting.
func TestShell(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, file, text string) string {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
		return file
	}
	up := func(t *testing.T, s *Supervisor, command string) *heard {
		h := &heard{over: make(chan struct{}), started: func(*chat) { s.Stop(0, 1) }}
		s.start(0, 1, other(command), "", "", h)
		return h
	}
	const agent = "#!/bin/sh\necho ready $$\necho \"$FROM_SHELL\"\ncat"
	t.Run("ready", func(t *testing.T) {
		t.Parallel()
		dir, mark := t.TempDir(), newMark(t)
		shell := write(t, filepath.Join(dir, "shell"), `#!/bin/sh
			test "$1 $2 $3" = "-l -i -c" || exit 1
			echo "welcome back"; sleep 300.`+mark+` &
			FROM_SHELL="two
lines"; test -d "`+dir+`/bin" && PATH="`+dir+`/bin:$PATH"; export FROM_SHELL PATH
			eval "$4"`)
		s, err := newSupervisor(t.TempDir(), shell, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		<-s.ready
		if n := left(t, mark); n != 0 {
			t.Errorf("%d processes of the shell are left", n)
		}
		h := up(t, s, "agent")
		<-h.over
		if h.chat != nil {
			t.Fatal("an agent that isn't installed has started")
		}
		if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "bin", "agent"), agent)
		h = up(t, s, "agent")
		h.ends(t, 0)
		if h.chat.said != "two\nlines\n" {
			t.Errorf("the agent has %q from the shell", h.chat.said)
		}
	})
	t.Run("hangs", func(t *testing.T) {
		if testing.Short() {
			t.Skip("it takes 12 seconds")
		}
		t.Parallel()
		dir, mark := t.TempDir(), newMark(t)
		s, err := newSupervisor(t.TempDir(), write(t, filepath.Join(dir, "shell"), "#!/bin/sh\ntrap '' TERM; sleep 300."+mark), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		h := up(t, s, write(t, filepath.Join(dir, "agent"), agent))
		h.ends(t, 10*time.Second+grace)
		if n := left(t, mark); n != 0 {
			t.Errorf("%d processes of the shell are left", n)
		}
	})
}

// A daemon that isn't killed leaves nothing in its folder.
func TestTidy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents.1.1.another-start", "2.3"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-s.ready
	s.Close()
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Errorf("%d files are left (%v)", len(files), err)
	}
	if err := s.host.reaper.Process.Signal(syscall.Signal(0)); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("the reaper is left: %v", err)
	}
}
