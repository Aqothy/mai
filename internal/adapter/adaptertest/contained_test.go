package adaptertest_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// uncontained is where a file of an adapter may run code of its own outside of adapter.Process.Go, or takes a panic
// for itself: such a panic ends the daemon, and no chat of the bench shows that before there is one.
func uncontained(files *token.FileSet, f *ast.File) (at []string) {
	report := func(n ast.Node, what string) { at = append(at, fmt.Sprintf("%s: %s", files.Position(n.Pos()), what)) }
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			report(n, "go")
		case *ast.SelectorExpr:
			switch n.Sel.Name {
			case "AfterFunc", "AddCleanup", "SetFinalizer":
				report(n, n.Sel.Name)
			case "Go": // also sync.WaitGroup's and errgroup.Group's. A process is called p or process
				var of string
				switch x := n.X.(type) {
				case *ast.Ident:
					of = x.Name
				case *ast.SelectorExpr:
					of = x.Sel.Name
				}
				if of != "p" && of != "process" {
					report(n, "Go of something else than the process")
				}
			}
		}
		return true
	})
	return at
}

func TestContained(t *testing.T) {
	paths, err := filepath.Glob("../../adapters/*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	adapters := map[string][]string{} // the files of each folder that has one
	for _, path := range paths {
		if !strings.HasSuffix(path, "_test.go") {
			adapters[filepath.Dir(path)] = append(adapters[filepath.Dir(path)], path)
		}
	}
	found := 0
	for _, paths := range adapters {
		files := token.NewFileSet()
		var parsed []*ast.File
		for _, path := range paths {
			f, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			parsed = append(parsed, f)
		}
		if !slices.ContainsFunc(parsed, func(f *ast.File) bool {
			return slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
				attach, ok := d.(*ast.FuncDecl)
				return ok && attach.Name.Name == "Attach" && attach.Recv != nil
			})
		}) {
			continue // it isn't an adapter.Driver
		}
		found++
		for _, f := range parsed {
			for _, at := range uncontained(files, f) {
				t.Errorf("%s: its panic would end the daemon; use Process.Go", at)
			}
		}
	}
	if found == 0 {
		t.Error("there is no adapter")
	}
}

func TestUncontained(t *testing.T) {
	for source, want := range map[string]int{
		"go f()": 1, "time.AfterFunc(1, f)": 1, "context.AfterFunc(ctx, f)": 1, "runtime.SetFinalizer(x, f)": 1, "wg.Go(f)": 1,
		"p.Go(func() { go f() })": 1, "var g errgroup.Group; g.Go(f)": 1, "p.Go(f); c.process.Go(f); f()": 0,
	} {
		files := token.NewFileSet()
		f, err := parser.ParseFile(files, "x.go", "package x\nfunc _() { "+source+" }", 0)
		if err != nil {
			t.Fatal(err)
		}
		if at := uncontained(files, f); len(at) != want {
			t.Errorf("%s: %v", source, at)
		}
	}
}
