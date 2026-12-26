package main

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
)

// mutant is one change to the kernel's source that a test should notice.
type mutant struct {
	Name string // where and what, without a line number, so it survives edits elsewhere
	Pos  string
}

// runtimeSource is added to the mutated kernel. Each function leaves its value alone unless its
// mutant is the one switched on, and notes when the mutant would have changed it: a run where
// it never would needs no second run to know that it can't tell. A mutant can make a loop without
// end, so one passed ten times as often as in any run ends in a panic: a timeout would burn a core
// until then, and depend on what else the machine does.
const runtimeSource = `package kernel

import (
	"os"
	"reflect"
	"strconv"
)

var Mutant, _ = strconv.Atoi(os.Getenv("MAID_MUTANT"))

var Differs [%d]bool

var Passed int

func pass(i int, differs bool) {
	if Mutant == 0 {
		Differs[i] = Differs[i] || differs
	} else if Passed++; Passed > 1<<27 {
		panic("a loop without end")
	}
}

func mutIs(i int, v, to bool) bool {
	pass(i, v != to)
	if Mutant == i {
		return to
	}
	return v
}

func mutRun(i int) bool {
	pass(i, true)
	return Mutant != i
}

func mutPick[T comparable](i int, v, to T) T {
	pass(i, v != to)
	if Mutant == i {
		return to
	}
	return v
}

func mutZero[T any](i int, v T) T {
	pass(i, Mutant == 0 && !Differs[i] && !reflect.ValueOf(&v).Elem().IsZero())
	if Mutant == i {
		var zero T
		return zero
	}
	return v
}
`

type instrumenter struct {
	fset    *token.FileSet
	file    string
	src     string
	fn      string
	edits   []edit
	mutants *[]mutant
	seen    map[string]int
}

type edit struct {
	at    int
	open  bool
	order int
	text  string
}

// instrument returns src with every mutation built in, switched on by its number: its place in
// mutants, counted from 1.
func instrument(file, src string, mutants *[]mutant) (string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	in := &instrumenter{fset: fset, file: file, src: src, mutants: mutants, seen: map[string]int{}}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			in.fn = fd.Name.Name
			ast.Inspect(fd.Body, in.visit)
		}
	}
	// At one offset, what ends there closes before anything opens, and the inner of two that
	// share an end or a start is the later one made.
	slices.SortFunc(in.edits, func(a, b edit) int {
		if c := cmp.Compare(a.at, b.at); c != 0 {
			return c
		}
		if a.open != b.open {
			if a.open {
				return 1
			}
			return -1
		}
		if a.open {
			return a.order - b.order
		}
		return b.order - a.order
	})
	var out strings.Builder
	last := 0
	for _, e := range in.edits {
		out.WriteString(src[last:e.at])
		out.WriteString(e.text)
		last = e.at
	}
	out.WriteString(src[last:])
	return out.String(), nil
}

func (in *instrumenter) text(n ast.Node) string {
	return in.src[in.offset(n.Pos()):in.offset(n.End())]
}

func (in *instrumenter) offset(p token.Pos) int { return in.fset.Position(p).Offset }

// wrap puts before, which holds the mutant's number as %d, and after around n.
func (in *instrumenter) wrap(n ast.Node, what, before, after string) {
	name := fmt.Sprintf("%s %s: %s", in.file, in.fn, strings.Join(strings.Fields(what), " "))
	if in.seen[name]++; in.seen[name] > 1 {
		name = fmt.Sprintf("%s #%d", name, in.seen[name])
	}
	*in.mutants = append(*in.mutants, mutant{name, in.fset.Position(n.Pos()).String()})
	id := len(*in.mutants)
	in.edits = append(in.edits,
		edit{in.offset(n.Pos()), true, id, fmt.Sprintf(before, id)},
		edit{in.offset(n.End()), false, id, after})
}

func (in *instrumenter) force(n ast.Expr, to bool) {
	in.wrap(n, fmt.Sprintf("%v for `%s`", to, in.text(n)), "mutIs(%d, (", fmt.Sprintf("), %v)", to))
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

// operands mutates each operand of an && or || chain to the value that leaves the others to
// decide, and reports whether e is one.
func (in *instrumenter) operands(e ast.Expr) bool {
	b, ok := unparen(e).(*ast.BinaryExpr)
	if !ok || b.Op != token.LAND && b.Op != token.LOR {
		return false
	}
	for _, x := range []ast.Expr{b.X, b.Y} {
		if y, ok := x.(*ast.BinaryExpr); ok && y.Op == b.Op {
			in.operands(x)
			continue
		}
		in.force(x, b.Op == token.LAND)
		in.operands(x)
	}
	return true
}

func (in *instrumenter) condition(e ast.Expr) {
	in.force(e, true)
	in.force(e, false)
	in.operands(e)
}

func (in *instrumenter) statements(list []ast.Stmt) {
	for _, s := range list {
		switch s := s.(type) {
		case *ast.ExprStmt:
			if c, ok := s.X.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "panic" {
					continue
				}
			}
		case *ast.AssignStmt:
			if s.Tok == token.DEFINE {
				continue
			}
		case *ast.IncDecStmt:
		default:
			continue
		}
		in.wrap(s, fmt.Sprintf("without `%s`", in.text(s)), "if mutRun(%d) { ", " }")
	}
}

func (in *instrumenter) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.BlockStmt:
		in.statements(n.List)
	case *ast.CaseClause:
		in.statements(n.Body)
	case *ast.IfStmt:
		in.condition(n.Cond)
	case *ast.SwitchStmt:
		if n.Tag == nil {
			for _, c := range n.Body.List {
				for _, e := range c.(*ast.CaseClause).List {
					in.condition(e)
				}
			}
		}
	case *ast.ReturnStmt:
		for _, r := range n.Results {
			if id, ok := r.(*ast.Ident); ok && (id.Name == "true" || id.Name == "false") {
				in.force(r, id.Name == "false")
			}
			in.operands(r)
		}
	case *ast.AssignStmt:
		for _, r := range n.Rhs {
			in.operands(r)
		}
	case *ast.CallExpr:
		for _, a := range n.Args {
			in.operands(a)
		}
	case *ast.KeyValueExpr:
		switch v := n.Value.(type) {
		case *ast.BasicLit, *ast.FuncLit, *ast.CompositeLit:
		case *ast.Ident:
			if v.Name != "nil" {
				in.wrap(v, fmt.Sprintf("zero for `%s`", in.text(n)), "mutZero(%d, ", ")")
			}
		default:
			if !in.operands(v) {
				in.wrap(v, fmt.Sprintf("zero for `%s`", in.text(n)), "mutZero(%d, ", ")")
			}
		}
	case *ast.BinaryExpr:
		x, y := in.text(n.X), in.text(n.Y)
		switch n.Op {
		case token.LSS, token.LEQ, token.GTR, token.GEQ:
			to := map[token.Token]string{token.LSS: "<=", token.LEQ: "<", token.GTR: ">=", token.GEQ: ">"}[n.Op]
			in.wrap(n, fmt.Sprintf("`%s` for `%s`", to, in.text(n)), "mutPick(%d, ", fmt.Sprintf(", %s %s %s)", x, to, y))
		case token.ADD, token.SUB:
			if l, ok := n.Y.(*ast.BasicLit); ok && l.Kind == token.INT {
				in.wrap(n, fmt.Sprintf("`%s` for `%s`", x, in.text(n)), "mutPick(%d, ", fmt.Sprintf(", %s)", x))
			} else if l, ok := n.X.(*ast.BasicLit); ok && l.Kind == token.INT {
				in.wrap(n, fmt.Sprintf("`%s` for `%s`", y, in.text(n)), "mutPick(%d, ", fmt.Sprintf(", %s)", y))
			}
		}
	}
	return true
}
