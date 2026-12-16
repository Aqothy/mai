package kernel

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/Aqothy/maiD/"

// pure are the standard packages the kernel may import: none does I/O or reads a clock or
// randomness, so a step stays a pure function. Add one only after vetting it.
var pure = map[string]bool{
	"cmp": true, "encoding/binary": true, "errors": true, "fmt": true, "maps": true,
	"math": true, "math/bits": true, "reflect": true, "slices": true, "sort": true,
	"strconv": true, "strings": true, "unicode/utf8": true,
}

// fmt is allowed for formatting only.
var fmtIO = regexp.MustCompile(`\bfmt\.F?(Print|Scan)`)

// TestNoIO fails if the kernel, or a package of this module it imports, imports anything
// that may do I/O. It reads every non-test file whatever its build tags, so the mutants
// build and every OS are covered.
func TestNoIO(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var walk func(pkg string)
	walk = func(pkg string) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		files, _ := filepath.Glob(filepath.Join(root, strings.TrimPrefix(pkg, module), "*.go"))
		if len(files) == 0 {
			t.Fatalf("%s: no Go files", pkg)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				switch {
				case strings.HasPrefix(path, module):
					walk(path)
				case !pure[path]:
					t.Errorf("%s imports %q, which isn't vetted as free of I/O", name, path)
				}
			}
			if m := fmtIO.Find(src); m != nil {
				t.Errorf("%s uses %s, which does I/O", name, m)
			}
		}
	}
	walk(module + "internal/core/kernel")
}
