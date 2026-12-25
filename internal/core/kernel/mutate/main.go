// Command mutate shows what the kernel's tests would miss. It makes every small change to the
// kernel's source that should matter (a condition forced or an operand of it dropped, a
// statement or a field left out, a bound moved by one), one at a time, and runs the unit tests
// and the checker against each. A change nothing notices is either a missing check or
// code that does nothing, so it fails, unless survivors.txt says why it is neither.
//
//	go run ./internal/core/kernel/mutate [-run regexp] [-by unit|checker] [-all]
package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	if withMutant != nil {
		check.Work(withMutant)
		return
	}
	d := &driver{noticed: map[int]string{}}
	only := flag.String("run", "", "only mutants whose name matches")
	flag.StringVar(&d.by, "by", "", "run only the unit tests (unit) or the checker (checker)")
	flag.BoolVar(&d.all, "all", false, "run the mutants survivors.txt lists too, to find those something notices now")
	flag.Parse()
	d.only = regexp.MustCompile(*only)
	err := d.run()
	if d.dir != "" && d.tempDir {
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

	dir       string
	tempDir   bool
	killsPath string
	mutants   []mutant // mutant i is i+1 everywhere else

	mu      sync.Mutex
	noticed map[int]string // by what
	differs []bool         // per mutant, whether it would have changed a value the checker met
}

func (d *driver) run() error {
	start := time.Now()
	known, err := survivors()
	if err != nil {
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

// writeIfChanged avoids rewriting unchanged overlay files so Go's build cache hits across runs.
func writeIfChanged(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return os.WriteFile(path, data, 0o600)
}

// build makes the two programs that hold every mutant: this one, as the worker, and the
// kernel's unit tests.
func (d *driver) build() error {
	out, err := exec.Command("go", "list", "-f", "{{.Dir}}", "github.com/Aqothy/maiD/internal/core/kernel").Output()
	if err != nil {
		return err
	}
	kernel := strings.TrimSpace(string(out))
	if cacheRoot, err := os.UserCacheDir(); err == nil {
		sum := sha256.Sum256([]byte(kernel))
		base := filepath.Join(cacheRoot, "maid-mutate")
		d.dir = filepath.Join(base, "overlay-"+hex.EncodeToString(sum[:6]))
		d.killsPath = filepath.Join(base, "kills.json")
		if err := os.MkdirAll(d.dir, 0o700); err != nil {
			d.dir = ""
		}
	}
	if d.dir == "" {
		if d.dir, err = os.MkdirTemp("", "mutate"); err != nil {
			return err
		}
		d.tempDir = true
	}
	link := filepath.Join(d.dir, "kernel")
	if target, err := os.Readlink(link); err != nil || target != kernel {
		_ = os.Remove(link)
		if err := os.Symlink(kernel, link); err != nil { // where the unit tests run
			return err
		}
	}
	files, err := filepath.Glob(filepath.Join(kernel, "*.go"))
	if err != nil {
		return err
	}
	slices.Sort(files)
	replace := map[string]string{}
	put := func(path, text string) error {
		dst := filepath.Join(d.dir, strconv.Itoa(len(replace))+".go")
		replace[path] = dst
		return writeIfChanged(dst, []byte(text))
	}
	var unitTests []string
	for _, path := range files {
		name := filepath.Base(path)
		if strings.HasSuffix(name, "_test.go") {
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if ok && fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "Test") && fd.Name.Name != "TestMain" {
					unitTests = append(unitTests, fd.Name.Name)
				}
			}
			continue
		}
		if skipped[name] {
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
	d.differs = make([]bool, len(d.mutants)+1)
	if err := put(filepath.Join(kernel, "zz_mutants.go"), fmt.Sprintf(runtimeSource, len(d.differs))); err != nil {
		return err
	}
	if err := put(filepath.Join(kernel, "zz_unit_worker_test.go"), unitWorkerSource(unitTests)); err != nil {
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
	if err := writeIfChanged(file, overlay); err != nil {
		return err
	}
	builds := [][]string{
		{"build", "-overlay", file, "-o", filepath.Join(d.dir, "worker"), "./mutate"},
		{"test", "-c", "-vet=off", "-overlay", file, "-o", filepath.Join(d.dir, "unit"), "."},
	}
	errs := make([]error, len(builds))
	var wg sync.WaitGroup
	for i, args := range builds {
		wg.Go(func() {
			cmd := exec.Command("go", args...)
			cmd.Dir = kernel
			if out, err := cmd.CombinedOutput(); err != nil {
				errs[i] = fmt.Errorf("go %s: %v\n%s", args[0], err, out)
			}
		})
	}
	wg.Wait()
	return cmp.Or(errs...)
}

// each calls do on 0 to n-1 across the pool's worker count.
func each(n int, do func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range check.Workers() {
		wg.Go(func() {
			for i := range next {
				do(i)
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

type unitReq struct{ Mutant int }

type unitResp struct {
	Failed  bool
	Differs []bool
}

type unitWorker struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *json.Decoder
}

type unitPool struct {
	command func() *exec.Cmd
	idle    chan *unitWorker
}

func newUnitPool(command func() *exec.Cmd) *unitPool {
	p := &unitPool{command: command, idle: make(chan *unitWorker, check.Workers())}
	for range cap(p.idle) {
		p.idle <- nil
	}
	return p
}

func (p *unitPool) do(mutant int) (resp unitResp, err error) {
	w := <-p.idle
	defer func() { p.idle <- w }()
	if w == nil {
		w = &unitWorker{cmd: p.command()}
		var out io.Reader
		if w.in, err = w.cmd.StdinPipe(); err == nil {
			out, err = w.cmd.StdoutPipe()
		}
		if err == nil {
			err = w.cmd.Start()
		}
		if err != nil {
			w = nil
			return resp, err
		}
		w.out = json.NewDecoder(out)
	}
	timer := time.AfterFunc(5*time.Second, func() { _ = w.cmd.Process.Kill() })
	if err = json.NewEncoder(w.in).Encode(unitReq{Mutant: mutant}); err == nil {
		err = w.out.Decode(&resp)
	}
	timer.Stop()
	if err != nil {
		_ = w.cmd.Process.Kill()
		err = fmt.Errorf("%w: %v", err, w.cmd.Wait())
		w = nil
	}
	return resp, err
}

func (p *unitPool) close() {
	for range cap(p.idle) {
		if w := <-p.idle; w != nil {
			_ = w.in.Close()
			_ = w.cmd.Wait()
		}
	}
}

func unitWorkerSource(tests []string) string {
	var b strings.Builder
	b.WriteString(`package kernel

import (
	"encoding/json"
	"flag"
	"os"
	"runtime"
	"slices"
	"testing"
)

type unitReq struct{ Mutant int }
type unitResp struct {
	Failed  bool
	Differs []bool
}

func TestMain(m *testing.M) {
	if os.Getenv("MAID_UNIT_WORKER") == "" {
		os.Exit(m.Run())
	}
	runtime.GOMAXPROCS(1)
	_ = flag.Set("test.short", "true")
	_ = flag.Set("test.run", "^$")
	flag.Parse()
	protoOut := os.Stdout
	if devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
		os.Stdout = devNull
		os.Stderr = devNull
	}
	// Run m.Run once matching nothing so testing initializes its internal cpuList.
	_ = m.Run()
	_ = flag.Set("test.run", "")
	wrap := func(fn func(*testing.T)) func(*testing.T) {
		return func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic: %v", r)
				}
			}()
			fn(t)
		}
	}
	all := []testing.InternalTest{
`)
	for _, name := range tests {
		fmt.Fprintf(&b, "\t\t{Name: %q, F: wrap(%s)},\n", name, name)
	}
	b.WriteString(`	}
	match := func(string, string) (bool, error) { return true, nil }
	enc := json.NewEncoder(protoOut)
	dec := json.NewDecoder(os.Stdin)
	for {
		var req unitReq
		if dec.Decode(&req) != nil {
			return
		}
		Mutant, Passed = req.Mutant, 0
		if req.Mutant == 0 {
			clear(Differs[:])
		}
		failed := false
		for _, tc := range all {
			// TestNoIO only parses source files on disk; running it on mutant 0 covers it.
			if req.Mutant != 0 && tc.Name == "TestNoIO" {
				continue
			}
			if !testing.RunTests(match, []testing.InternalTest{tc}) {
				failed = true
				break
			}
		}
		resp := unitResp{Failed: failed}
		if req.Mutant == 0 {
			resp.Differs = slices.Clone(Differs[:])
		}
		if enc.Encode(resp) != nil {
			return
		}
	}
}
`)
	return b.String()
}

func (d *driver) units(mutants []int) error {
	pool := newUnitPool(func() *exec.Cmd {
		cmd := exec.Command(filepath.Join(d.dir, "unit"))
		cmd.Dir = filepath.Join(d.dir, "kernel")
		cmd.Env = append(os.Environ(), "MAID_UNIT_WORKER=1", "GOMAXPROCS=1")
		return cmd
	})
	defer pool.close()
	base, err := pool.do(0)
	if err != nil {
		return fmt.Errorf("the unit tests fail without a mutant: %w", err)
	}
	if base.Failed {
		return fmt.Errorf("the unit tests fail without a mutant")
	}
	var active []int
	for _, m := range mutants {
		if m < len(base.Differs) && base.Differs[m] {
			active = append(active, m)
		}
	}
	each(len(active), func(i int) {
		m := active[i]
		resp, err := pool.do(m)
		if err != nil || resp.Failed {
			d.notice(m, "the unit tests")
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

type killHint struct {
	Walks int    `json:"w,omitempty"`
	Seed  uint64 `json:"s,omitempty"`
	Scope string `json:"sc,omitempty"`
}

func loadKills(path string) map[string]killHint {
	out := map[string]killHint{}
	if path == "" {
		return out
	}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func saveKills(path string, hints map[string]killHint) {
	if path == "" {
		return
	}
	raw, err := json.Marshal(hints)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "kills-*.tmp")
	if err != nil {
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		return
	}
	_ = os.Rename(name, path)
}

func (d *driver) checker(mutants []int, say func(string)) error {
	pool := check.NewPool(func() *exec.Cmd { return exec.Command(filepath.Join(d.dir, "worker")) })
	defer pool.Close()
	scopes := check.Scopes()
	name := func(t check.Task) string {
		if t.Walks > 0 {
			return "random walks"
		}
		return scopes[t.Scope].Name
	}
	var tasks []check.Task
	for i := range uint64(walkBlocks) {
		tasks = append(tasks, check.Task{Walks: 100, Seed: i})
	}
	for i := range scopes {
		tasks = append(tasks, check.Task{Scope: i, MaxStates: maxStates})
	}
	base := make(map[check.Task]check.Answer, len(tasks))
	var failed error
	each(len(tasks), func(i int) {
		a, err := pool.Do(tasks[i])
		if err == nil && a.Violation != "" && a.States <= maxStates {
			err = fmt.Errorf("%s fails without a mutant: %s", name(tasks[i]), a.Violation)
		}
		d.mu.Lock()
		base[tasks[i]], failed = a, cmp.Or(failed, err)
		for i, differs := range a.Differs {
			d.differs[i] = d.differs[i] || differs
		}
		d.mu.Unlock()
	})
	if failed != nil {
		return failed
	}
	tasks = slices.DeleteFunc(tasks, func(t check.Task) bool { return base[t].States > maxStates })
	say(fmt.Sprintf("%d blocks of walks and %d scopes pass without a mutant", walkBlocks, len(tasks)-walkBlocks))
	slices.SortStableFunc(tasks[walkBlocks:], func(a, b check.Task) int { return cmp.Compare(base[a].States, base[b].States) })

	// Interleave tiny scopes ahead of walk blocks 5..50 so mutants caught by a specific small
	// scope fail in milliseconds instead of wading through 5,000 random walks first.
	const headWalks = 5
	var ordered []check.Task
	ordered = append(ordered, tasks[:min(headWalks, walkBlocks)]...)
	var restScopes []check.Task
	for _, t := range tasks[walkBlocks:] {
		if base[t].States <= 100 {
			ordered = append(ordered, t)
		} else {
			restScopes = append(restScopes, t)
		}
	}
	ordered = append(ordered, tasks[min(headWalks, walkBlocks):walkBlocks]...)
	ordered = append(ordered, restScopes...)

	byHint := make(map[killHint]check.Task, len(ordered))
	hintOf := func(t check.Task) killHint {
		if t.Walks > 0 {
			return killHint{Walks: t.Walks, Seed: t.Seed}
		}
		return killHint{Scope: scopes[t.Scope].Name}
	}
	for _, t := range ordered {
		byHint[hintOf(t)] = t
	}
	kills := loadKills(d.killsPath)
	updated := maps.Clone(kills)

	tryTask := func(m int, t check.Task) bool {
		if !base[t].Differs[m] { // it changes nothing there
			return false
		}
		with := t
		with.Mutant, with.MaxStates = m, 1000+20*base[t].States
		a, err := pool.Do(with)
		if err != nil {
			a.Violation = "the checker died: " + err.Error()
		}
		if a.Violation != "" {
			d.notice(m, name(t)+": "+a.Violation)
			d.mu.Lock()
			updated[d.mutants[m-1].Name] = hintOf(t)
			d.mu.Unlock()
			return true
		}
		return false
	}

	each(len(mutants), func(i int) {
		m := mutants[i]
		mname := d.mutants[m-1].Name
		var tried check.Task
		var hasTried bool
		if h, ok := kills[mname]; ok {
			if t, ok := byHint[h]; ok {
				if tryTask(m, t) {
					return
				}
				tried, hasTried = t, true
			}
		}
		for _, t := range ordered {
			if hasTried && t == tried {
				continue
			}
			if tryTask(m, t) {
				return
			}
		}
	})
	saveKills(d.killsPath, updated)
	return nil
}
