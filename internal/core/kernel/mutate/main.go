// Command mutate shows what the kernel's tests would miss. It makes every small change to the
// kernel's source that should matter (a condition forced or an operand of it dropped, a
// statement or a field left out, a bound moved by one), one at a time, and runs the unit tests
// and the checker against each. A change nothing notices is either a missing check or
// code that does nothing, so it fails, unless survivors.txt says why it is neither.
//
//	go run ./internal/core/kernel/mutate [-run regexp] [-by unit|checker] [-all]
package main

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Aqothy/maiD/internal/core/kernel/check"
)

//go:embed survivors.txt
var survivorsFile string

// skipped are files whose mutants say nothing: the self-checks never fail on a correct kernel.
var skipped = map[string]bool{"asserts.go": true}

func main() {
	if mutantOn != nil {
		worker()
		return
	}
	d := &driver{noticed: map[int]string{}, differs: map[int]bool{}}
	only := flag.String("run", "", "only mutants whose name matches")
	flag.StringVar(&d.by, "by", "", "run only the unit tests (unit) or the checker (checker)")
	flag.BoolVar(&d.all, "all", false, "run the mutants survivors.txt lists too, to find those something notices now")
	flag.Parse()
	d.only = regexp.MustCompile(*only)
	err := d.run()
	if d.dir != "" {
		os.RemoveAll(d.dir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mutate:", err)
		os.Exit(1)
	}
}

type driver struct {
	by   string
	only *regexp.Regexp
	all  bool

	dir     string
	mutants []mutant // mutant i is i+1 everywhere else

	mu      sync.Mutex
	noticed map[int]string // by what
	differs map[int]bool   // the mutants that changed a value the checker met
}

func (d *driver) run() error {
	start := time.Now()
	known, err := survivors()
	if err != nil {
		return err
	}
	if d.dir, err = os.MkdirTemp("", "mutate"); err != nil {
		return err
	}
	if err := d.build(); err != nil {
		return err
	}
	names := map[string]bool{}
	var todo []int
	for i, m := range d.mutants {
		names[m.Name] = true
		if d.only.MatchString(m.Name) && (d.all || known[m.Name] == "") {
			todo = append(todo, i+1)
		}
	}
	gone := slices.DeleteFunc(slices.Sorted(maps.Keys(known)), func(name string) bool { return names[name] })
	if len(gone) > 0 {
		return fmt.Errorf("survivors.txt lists mutants there no longer are:\n%s", strings.Join(gone, "\n"))
	}
	say := func(what string) { fmt.Printf("%4.0fs %s\n", time.Since(start).Seconds(), what) }
	say(fmt.Sprintf("%d of %d mutants to run, %d listed in survivors.txt", len(todo), len(d.mutants), len(known)))
	left := func() []int {
		return slices.DeleteFunc(slices.Clone(todo), func(i int) bool { return d.noticed[i] != "" })
	}
	if d.by != "checker" {
		if err := d.units(left()); err != nil {
			return err
		}
		say(fmt.Sprintf("%d noticed by the unit tests", len(d.noticed)))
	}
	if d.by != "unit" {
		if err := d.checker(left(), say); err != nil {
			return err
		}
		say(fmt.Sprintf("%d noticed", len(d.noticed)))
	}
	var wrong []string
	for _, i := range todo {
		m := d.mutants[i-1]
		switch by := d.noticed[i]; {
		case by == "" && known[m.Name] == "":
			what := "nothing notices"
			if d.by != "unit" && !d.differs[i] {
				what = "the checker never meets"
			}
			wrong = append(wrong, fmt.Sprintf("%s\n    %s %s", m.Pos, what, m.Name))
		case by != "" && known[m.Name] != "":
			wrong = append(wrong, fmt.Sprintf("%s\n    survivors.txt lists %s, noticed by %s", m.Pos, m.Name, by))
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("%d wrong:\n%s", len(wrong), strings.Join(wrong, "\n"))
	}
	return nil
}

// survivors reads survivors.txt: a reason, indented, after the mutants it is for.
func survivors() (map[string]string, error) {
	out := map[string]string{}
	var names []string
	for line := range strings.Lines(survivorsFile) {
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "\t"):
			for _, n := range names {
				out[n] = strings.TrimSpace(line)
			}
			names = nil
		default:
			names = append(names, line)
		}
	}
	if len(names) > 0 {
		return nil, fmt.Errorf("survivors.txt: no reason for %s", names[0])
	}
	return out, nil
}

// build makes the two programs that hold every mutant: this one, as the worker, and the
// kernel's unit tests.
func (d *driver) build() error {
	out, err := exec.Command("go", "list", "-f", "{{.Dir}}", "github.com/Aqothy/maiD/internal/core/kernel").Output()
	if err != nil {
		return err
	}
	kernel := strings.TrimSpace(string(out))
	if err := os.Symlink(kernel, filepath.Join(d.dir, "kernel")); err != nil { // where the unit tests run
		return err
	}
	files, err := filepath.Glob(filepath.Join(kernel, "*.go"))
	if err != nil {
		return err
	}
	replace := map[string]string{}
	put := func(path, text string) error {
		replace[path] = filepath.Join(d.dir, strconv.Itoa(len(replace))+".go")
		return os.WriteFile(replace[path], []byte(text), 0o600)
	}
	for _, path := range files {
		name := filepath.Base(path)
		if strings.HasSuffix(name, "_test.go") || skipped[name] {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text, err := instrument(name, string(src), &d.mutants)
		if err != nil {
			return err
		}
		if err := put(path, text); err != nil {
			return err
		}
	}
	if err := put(filepath.Join(kernel, "zz_mutants.go"), runtimeSource); err != nil {
		return err
	}
	if err := put(filepath.Join(kernel, "mutate", "zz_switch.go"), switchSource); err != nil {
		return err
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return err
	}
	file := filepath.Join(d.dir, "overlay.json")
	if err := os.WriteFile(file, overlay, 0o600); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"build", "-overlay", file, "-o", filepath.Join(d.dir, "worker"), "./mutate"},
		{"test", "-c", "-vet=off", "-overlay", file, "-o", filepath.Join(d.dir, "unit"), "."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = kernel
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go %s: %v\n%s", args[0], err, out)
		}
	}
	return nil
}

// each calls do on 0 to n-1, each core GOMAXPROCS allows with a worker of its own.
func (d *driver) each(n int, do func(w *proc, i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			w := &proc{path: filepath.Join(d.dir, "worker")}
			defer w.stop()
			for i := range next {
				do(w, i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

func (d *driver) notice(mutant int, by string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.noticed[mutant] = by
}

func (d *driver) units(mutants []int) error {
	run := func(mutant int) error {
		cmd := exec.Command(filepath.Join(d.dir, "unit"), "-test.short", "-test.failfast", "-test.timeout=5s")
		cmd.Dir = filepath.Join(d.dir, "kernel")
		cmd.Env = append(os.Environ(), "MAID_MUTANT="+strconv.Itoa(mutant), "GOMAXPROCS=1")
		return cmd.Run()
	}
	if err := run(0); err != nil {
		return fmt.Errorf("the unit tests fail without a mutant: %w", err)
	}
	d.each(len(mutants), func(_ *proc, i int) {
		if run(mutants[i]) != nil {
			d.notice(mutants[i], "the unit tests")
		}
	})
	return nil
}

// What a mutant is run through until something notices it: blocks of random walks, which notice
// most within a second, then the scopes, cheapest first. The larger scopes are left out: they
// take most of the time, and a mutant only they notice deserves a small one that does.
const (
	walkBlocks = 50
	maxStates  = 500
)

func (d *driver) checker(mutants []int, say func(string)) error {
	configs := check.Scopes()
	name := func(p probe) string {
		if p.Walks > 0 {
			return fmt.Sprintf("random walks %d", p.Walks)
		}
		return configs[p.Scope].Name
	}
	var probes []probe
	for i := range uint64(walkBlocks) {
		probes = append(probes, probe{Walks: i + 1})
	}
	for i := range configs {
		probes = append(probes, probe{Scope: i})
	}
	base := make(map[probe]answer, len(probes))
	var failed error
	d.each(len(probes), func(w *proc, i int) {
		a, err := w.ask(task{probe: probes[i], MaxStates: maxStates})
		if err == nil && a.Violation != "" && a.States <= maxStates {
			err = fmt.Errorf("%s fails without a mutant: %s", name(probes[i]), a.Violation)
		}
		d.mu.Lock()
		base[probes[i]], failed = a, cmp.Or(failed, err)
		maps.Copy(d.differs, a.Differs)
		d.mu.Unlock()
	})
	if failed != nil {
		return failed
	}
	probes = slices.DeleteFunc(probes, func(p probe) bool { return base[p].States > maxStates })
	say(fmt.Sprintf("%d blocks of walks and %d scopes pass without a mutant", walkBlocks, len(probes)-walkBlocks))
	slices.SortStableFunc(probes[walkBlocks:], func(a, b probe) int { return cmp.Compare(base[a].States, base[b].States) })
	done := 0
	d.each(len(mutants), func(w *proc, i int) {
		m := mutants[i]
		for _, p := range probes {
			if !base[p].Differs[m] { // it changes nothing there
				continue
			}
			a, err := w.ask(task{probe: p, Mutant: m, MaxStates: 1000 + 20*base[p].States})
			if err != nil {
				a.Violation = "the checker died: " + err.Error()
			}
			if a.Violation != "" {
				d.notice(m, name(p)+": "+a.Violation)
				break
			}
		}
		d.mu.Lock()
		if done++; done%200 == 0 {
			say(fmt.Sprintf("%d of %d run through the checker, %d noticed in all", done, len(mutants), len(d.noticed)))
		}
		d.mu.Unlock()
	})
	return nil
}

// proc is a worker process, started when first asked. A mutant can make it loop or run out of
// stack; the next question then starts another.
type proc struct {
	path string
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *json.Decoder
}

// limit is far over what the slowest scope takes.
const limit = time.Minute

func (p *proc) ask(t task) (a answer, err error) {
	if p.cmd == nil {
		p.cmd = exec.Command(p.path)
		p.cmd.Env = append(os.Environ(), "GOMAXPROCS=1", "MAID_CHECK_HEAP_GB=1")
		var out io.Reader
		if p.in, err = p.cmd.StdinPipe(); err != nil {
			return a, err
		}
		if out, err = p.cmd.StdoutPipe(); err != nil {
			return a, err
		}
		if err = p.cmd.Start(); err != nil {
			return a, err
		}
		p.out = json.NewDecoder(out)
	}
	watch := time.AfterFunc(limit, func() { _ = p.cmd.Process.Kill() })
	defer watch.Stop()
	if err = json.NewEncoder(p.in).Encode(t); err == nil {
		err = p.out.Decode(&a)
	}
	if err != nil {
		p.stop()
	}
	return a, err
}

func (p *proc) stop() {
	if p.cmd != nil {
		// Its answer, if any, was read: how it ends says nothing.
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
		p.cmd = nil
	}
}
