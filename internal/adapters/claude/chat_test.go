package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// talk is one Claude Code, with the adapter alone.
type talk struct {
	t        *testing.T
	model    *fakeModel
	address  string // of the model
	folder   string // of the project
	config   string
	env      []string // more of its own
	program  string
	instance adapter.Instance
	stop     func() // kills it

	events chan adapter.Event
	last   model.EffectID
	now    func(adapter.Event)    // sees each event before Claude Code can go on
	holds  func(line string) bool // has the end of its input wait until it has written such a line, or has ended

	mu    sync.Mutex
	args  []string
	lines []string // that it wrote
}

// newTalk has yet to start.
func newTalk(t *testing.T, reply func(apiRequest) reply) *talk {
	needsClaude(t)
	t.Parallel()
	k := &talk{t: t, program: installed, folder: filepath.Join(t.TempDir(), "a project"), config: t.TempDir()}
	if err := os.Mkdir(k.folder, 0o700); err != nil {
		t.Fatal(err)
	}
	k.model, k.address = api.add(t, reply)
	return k
}

// late starts Claude Code once it is told the rest, as the supervisor does.
type late struct {
	io.WriteCloser
	hold  func()
	start func(adapter.Rest) error
}

func (l *late) Write(p []byte) (int, error) {
	if l.start == nil {
		return l.WriteCloser.Write(p)
	}
	var rest adapter.Rest
	err := errors.Join(json.Unmarshal(p, &rest), l.start(rest))
	l.start = nil
	return len(p), err
}

// ending closes w too, once there is no more to read.
type ending struct {
	io.Reader
	w io.Closer
}

func (e ending) Read(p []byte) (int, error) {
	n, err := e.Reader.Read(p)
	if err != nil {
		_ = e.w.Close()
	}
	return n, err
}

func (l *late) Close() error {
	l.hold()
	return l.WriteCloser.Close()
}

// starts runs another Claude Code, without its session.
func (k *talk) starts() {
	k.t.Helper()
	how := Driver{}.Describe("")
	cmd := exec.Command(k.program, how.Args...)
	cmd.Dir, cmd.SysProcAttr = k.folder, &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(k.environment(how.Without), how.Env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		k.t.Fatal(err)
	}
	stdout, w, err := os.Pipe()
	if err != nil {
		k.t.Fatal(err)
	}
	cmd.Stdout = w
	events, now := make(chan adapter.Event, 10_000), k.now
	k.events = events
	held := make(chan struct{})
	if k.holds == nil {
		close(held)
	}
	in := &late{stdin, func() { <-held }, func(rest adapter.Rest) error {
		cmd.Args, cmd.Env = append(cmd.Args, rest.Args...), append(cmd.Env, rest.Env...)
		k.mu.Lock()
		k.args = append(rest.Args, rest.Env...)
		k.mu.Unlock()
		defer w.Close() // else its output never ends
		return cmd.Start()
	}}
	noted, note := io.Pipe()
	go func() {
		for lines := bufio.NewReader(noted); ; {
			line, err := lines.ReadString('\n')
			if k.holds != nil && (err != nil || k.holds(line)) {
				k.holds = nil
				close(held)
			}
			if err != nil {
				return
			}
			k.mu.Lock()
			k.lines = append(k.lines, line)
			k.mu.Unlock()
		}
	}()
	p := adapter.Process{Env: cmd.Env, Input: in, Output: ending{io.TeeReader(stdout, note), note}, Go: func(do func()) { go do() }}
	k.instance, _, err = Driver{}.Attach(p, stream(func(ev adapter.Event) {
		if now != nil {
			now(ev)
		}
		events <- ev
	}))
	if err != nil {
		k.t.Fatal(err)
	}
	k.stop = sync.OnceFunc(func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		_ = w.Close() // if it never started
		_ = cmd.Wait()
		k.instance.Close()
		_ = stdout.Close()
		_ = note.Close()
	})
	k.t.Cleanup(k.stop)
}

// environment is the person's.
func (k *talk) environment(without []string) []string {
	env := append(os.Environ(), "ANTHROPIC_BASE_URL="+k.address, "CLAUDE_CONFIG_DIR="+k.config, "PWD="+k.folder)
	return slices.DeleteFunc(append(env, k.env...), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains(without, name)
	})
}

type stream func(adapter.Event)

func (s stream) Emit(ev adapter.Event) { s(ev) }

func (k *talk) do(do adapter.Do) model.EffectID {
	k.last++
	k.instance.Submit(adapter.Command{ID: k.last, Session: 7, Do: do})
	return k.last
}

// hears waits for the next event.
func (k *talk) hears() adapter.Event {
	k.t.Helper()
	select {
	case ev := <-k.events:
		return ev
	case <-time.After(10 * time.Second):
		k.mu.Lock()
		defer k.mu.Unlock()
		var wrote strings.Builder
		for _, line := range k.lines {
			fmt.Fprintf(&wrote, "%.600s\n", line)
		}
		k.t.Fatalf("nothing more comes. Claude Code wrote:\n%s", &wrote)
		panic("unreachable")
	}
}

// heard waits for an event of type T, and gives it with all before it.
func heard[T adapter.Says](k *talk) (T, []adapter.Event) {
	k.t.Helper()
	for before := []adapter.Event(nil); ; {
		ev := k.hears()
		before = append(before, ev)
		if x, ok := ev.Says.(T); ok {
			return x, before
		}
	}
}

func (k *talk) opens(session string, asks ...model.DeliveryID) adapter.SessionOpened {
	k.t.Helper()
	k.starts()
	how := adapter.OpenNew
	if session != "" {
		how = adapter.OpenResume
	}
	k.do(adapter.Open{How: how, Session: session, Asks: asks})
	opened, _ := heard[adapter.SessionOpened](k)
	return opened
}

func (k *talk) sends(d model.DeliveryID, join, text string) {
	k.do(adapter.Prompt{Delivery: d, Join: join, Message: adapter.Message{Text: text}})
}

// says is all text of the items of kind.
func texts(events []adapter.Event, kind model.ItemKind) string {
	kinds := map[string]model.ItemKind{} // of those that begin here
	var b strings.Builder
	for _, ev := range events {
		switch x := ev.Says.(type) {
		case adapter.ItemUpsert:
			kinds[x.Item] = x.Kind
		case adapter.ItemAppend:
			if of, ok := kinds[x.Item]; ok && of == kind {
				b.WriteString(x.Text)
			}
		}
	}
	return b.String()
}

// asked is the requests of the API that the model got.
func (f *fakeModel) requests() []apiRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apiRequest(nil), f.asked...)
}
