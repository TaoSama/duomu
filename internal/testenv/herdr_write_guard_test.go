package testenv

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var guardedHerdrWriteMethods = map[string]string{
	"agent.prompt":   "Herdr.Prompt (or Herdr.submit via Herdr.writePane)",
	"pane.send_text": "Herdr.SendText (via Herdr.writePane)",
	"pane.send_keys": "Herdr.SendKeys (via Herdr.writePane)",
	"pane.close":     "Herdr.ClosePane (via Herdr.writePane)",
}

type herdrWriteViolation struct {
	file   string
	line   int
	method string
	fix    string
}

func (v herdrWriteViolation) String() string {
	return fmt.Sprintf(
		"%s:%d: [no-direct-herdr-write] direct Herdr.Call(%q) bypasses pane guard — use %s (see docs/pitfall/delivery.md)",
		v.file, v.line, v.method, v.fix,
	)
}

func collectDirStringConsts(files []*ast.File) map[string]string {
	consts := map[string]string{}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					if val, err := strconv.Unquote(lit.Value); err == nil {
						consts[name.Name] = val
					}
				}
			}
		}
	}
	return consts
}

func resolveGuardedWriteMethod(expr ast.Expr, consts map[string]string, isShadowed func(string) bool) (string, bool) {
	switch v := expr.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			if s, err := strconv.Unquote(v.Value); err == nil {
				if _, ok := guardedHerdrWriteMethods[s]; ok {
					return s, true
				}
			}
		}
	case *ast.Ident:
		if isShadowed(v.Name) {
			return "", false
		}
		if s, ok := consts[v.Name]; ok {
			if _, ok := guardedHerdrWriteMethods[s]; ok {
				return s, true
			}
		}
	}
	return "", false
}

func isWritePaneCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "writePane"
}

func addFieldListNames(scope map[string]bool, list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, f := range list.List {
		for _, id := range f.Names {
			if id.Name != "_" {
				scope[id.Name] = true
			}
		}
	}
}

func addShortDeclNames(scope map[string]bool, exprs []ast.Expr) {
	for _, e := range exprs {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
			scope[id.Name] = true
		}
	}
}

func checkHerdrWritesInFile(fset *token.FileSet, file *ast.File, rel string, consts map[string]string) []herdrWriteViolation {
	var out []herdrWriteViolation
	var scopes []map[string]bool

	pushScope := func() map[string]bool {
		s := map[string]bool{}
		scopes = append(scopes, s)
		return s
	}
	popScope := func() {
		scopes = scopes[:len(scopes)-1]
	}
	curScope := func() map[string]bool {
		if len(scopes) == 0 {
			return nil
		}
		return scopes[len(scopes)-1]
	}
	isShadowed := func(name string) bool {
		for i := len(scopes) - 1; i >= 0; i-- {
			if scopes[i][name] {
				return true
			}
		}
		return false
	}

	var walk func(n ast.Node, insideWritePane bool)
	walk = func(n ast.Node, insideWritePane bool) {
		if n == nil {
			return
		}
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Body == nil {
				return
			}
			s := pushScope()
			addFieldListNames(s, x.Recv)
			if x.Type != nil {
				addFieldListNames(s, x.Type.Params)
				addFieldListNames(s, x.Type.Results)
			}
			walk(x.Body, insideWritePane)
			popScope()
			return
		case *ast.FuncLit:
			if x.Body == nil {
				return
			}
			s := pushScope()
			if x.Type != nil {
				addFieldListNames(s, x.Type.Params)
				addFieldListNames(s, x.Type.Results)
			}
			walk(x.Body, insideWritePane)
			popScope()
			return
		case *ast.BlockStmt:
			if x == nil {
				return
			}
			pushScope()
			for _, stmt := range x.List {
				walk(stmt, insideWritePane)
			}
			popScope()
			return
		case *ast.IfStmt:
			pushScope()
			walk(x.Init, insideWritePane)
			walk(x.Cond, insideWritePane)
			walk(x.Body, insideWritePane)
			walk(x.Else, insideWritePane)
			popScope()
			return
		case *ast.ForStmt:
			pushScope()
			walk(x.Init, insideWritePane)
			walk(x.Cond, insideWritePane)
			walk(x.Post, insideWritePane)
			walk(x.Body, insideWritePane)
			popScope()
			return
		case *ast.RangeStmt:
			s := pushScope()
			walk(x.X, insideWritePane)
			if x.Tok == token.DEFINE {
				addShortDeclNames(s, []ast.Expr{x.Key, x.Value})
			} else {
				walk(x.Key, insideWritePane)
				walk(x.Value, insideWritePane)
			}
			walk(x.Body, insideWritePane)
			popScope()
			return
		case *ast.SwitchStmt:
			pushScope()
			walk(x.Init, insideWritePane)
			walk(x.Tag, insideWritePane)
			walk(x.Body, insideWritePane)
			popScope()
			return
		case *ast.TypeSwitchStmt:
			pushScope()
			walk(x.Init, insideWritePane)
			walk(x.Assign, insideWritePane)
			walk(x.Body, insideWritePane)
			popScope()
			return
		case *ast.CaseClause:
			pushScope()
			for _, e := range x.List {
				walk(e, insideWritePane)
			}
			for _, stmt := range x.Body {
				walk(stmt, insideWritePane)
			}
			popScope()
			return
		case *ast.CommClause:
			pushScope()
			walk(x.Comm, insideWritePane)
			for _, stmt := range x.Body {
				walk(stmt, insideWritePane)
			}
			popScope()
			return
		case *ast.AssignStmt:
			for _, rhs := range x.Rhs {
				walk(rhs, insideWritePane)
			}
			if x.Tok == token.DEFINE {
				if s := curScope(); s != nil {
					addShortDeclNames(s, x.Lhs)
				}
			} else {
				for _, lhs := range x.Lhs {
					walk(lhs, insideWritePane)
				}
			}
			return
		case *ast.DeclStmt:
			if gen, ok := x.Decl.(*ast.GenDecl); ok && (gen.Tok == token.VAR || gen.Tok == token.CONST) {
				s := curScope()
				for _, spec := range gen.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, val := range vs.Values {
							walk(val, insideWritePane)
						}
						if s != nil {
							for _, id := range vs.Names {
								if id.Name != "_" {
									s[id.Name] = true
								}
							}
						}
					}
				}
				return
			}
		case *ast.CallExpr:
			if isWritePaneCall(x) {
				for _, arg := range x.Args {
					walk(arg, true)
				}
				return
			}
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Call" || sel.Sel.Name == "call") && len(x.Args) >= 2 {
				if method, guarded := resolveGuardedWriteMethod(x.Args[1], consts, isShadowed); guarded && !insideWritePane {
					pos := fset.Position(x.Pos())
					out = append(out, herdrWriteViolation{
						file:   rel,
						line:   pos.Line,
						method: method,
						fix:    guardedHerdrWriteMethods[method],
					})
				}
			}
		}

		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			walk(child, insideWritePane)
			return false
		})
	}
	walk(file, false)
	return out
}

func findDirectHerdrWrites(root string) ([]herdrWriteViolation, error) {
	byDir := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".claude", "vendor", "node_modules", "dist", "docs", "web", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		byDir[dir] = append(byDir[dir], path)
		return nil
	})
	if err != nil {
		return nil, err
	}

	var violations []herdrWriteViolation
	for _, paths := range byDir {
		sort.Strings(paths)
		fset := token.NewFileSet()
		parsed := make([]*ast.File, 0, len(paths))
		rels := make([]string, 0, len(paths))
		for _, path := range paths {
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", path, err)
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				rel = path
			}
			parsed = append(parsed, file)
			rels = append(rels, filepath.ToSlash(rel))
		}
		consts := collectDirStringConsts(parsed)
		for i, file := range parsed {
			violations = append(violations, checkHerdrWritesInFile(fset, file, rels[i], consts)...)
		}
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].file != violations[j].file {
			return violations[i].file < violations[j].file
		}
		return violations[i].line < violations[j].line
	})
	return violations, nil
}

// TestNoDirectHerdrWrite ensures every non-test Go write/close RPC to a herdr
// pane executes inside Herdr.writePane so pane identity guards are never bypassed.
func TestNoDirectHerdrWrite(t *testing.T) {
	violations, err := findDirectHerdrWrites(repoRoot(t))
	if err != nil {
		t.Fatalf("herdr write guard scan failed: %v", err)
	}
	if len(violations) > 0 {
		lines := make([]string, len(violations))
		for i, v := range violations {
			lines[i] = v.String()
		}
		t.Fatalf("direct herdr pane writes bypass guard:\n%s", strings.Join(lines, "\n"))
	}
}

func TestFindDirectHerdrWritesSamples(t *testing.T) {
	writeFiles := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for rel, src := range files {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	t.Run("rejects direct write and close calls including package constants", func(t *testing.T) {
		root := writeFiles(t, map[string]string{
			"pkg/consts.go": `package sample
const sendTextMethod = "pane.send_text"
`,
			"pkg/bad.go": `package sample
import "context"
type h struct{}
func (x *h) Call(ctx context.Context, method string, params any, out any) error { return nil }
func bad(ctx context.Context, x *h) {
	_ = x.Call(ctx, "agent.prompt", nil, nil)
	_ = x.Call(ctx, sendTextMethod, nil, nil)
	_ = x.Call(ctx, "pane.send_keys", nil, nil)
	_ = x.Call(ctx, "pane.close", nil, nil)
}
`,
		})
		violations, err := findDirectHerdrWrites(root)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(violations) != 4 {
			t.Fatalf("got %d violations, want 4: %v", len(violations), violations)
		}
		want := []struct {
			method string
			hint   string
		}{
			{"agent.prompt", "Herdr.Prompt"},
			{"pane.send_text", "Herdr.SendText"},
			{"pane.send_keys", "Herdr.SendKeys"},
			{"pane.close", "Herdr.ClosePane"},
		}
		for i, w := range want {
			msg := violations[i].String()
			if violations[i].method != w.method || !strings.Contains(msg, w.hint) {
				t.Errorf("violation[%d] = %q, want method %q and hint %q", i, msg, w.method, w.hint)
			}
		}
	})

	t.Run("allows guarded writePane calls, read-only RPCs, bodyless declarations, testdata, and shadowed local names", func(t *testing.T) {
		root := writeFiles(t, map[string]string{
			"pkg/consts.go": `package sample
const sendKeysMethod = "pane.send_keys"
const sendTextMethod = "pane.send_text"
`,
			"pkg/good.go": `package sample
import "context"
type h struct{}
func external()
func (x *h) Call(ctx context.Context, method string, params any, out any) error { return nil }
func (x *h) writePane(ctx context.Context, id string, fn func() error) error { return fn() }
func good(ctx context.Context, x *h) error {
	_ = x.Call(ctx, "pane.list", nil, nil)
	_ = x.Call(ctx, "pane.capture", nil, nil)
	return x.writePane(ctx, "p1", func() error {
		_ = x.Call(ctx, "agent.prompt", nil, nil)
		_ = x.Call(ctx, sendKeysMethod, nil, nil)
		return x.Call(ctx, "pane.close", nil, nil)
	})
}
func shadowedParam(ctx context.Context, x *h, sendTextMethod string) {
	_ = x.Call(ctx, sendTextMethod, nil, nil)
}
func shadowedLocal(ctx context.Context, x *h) {
	sendTextMethod := "pane.list"
	_ = x.Call(ctx, sendTextMethod, nil, nil)
	{
		const sendKeysMethod = "pane.capture"
		_ = x.Call(ctx, sendKeysMethod, nil, nil)
	}
}
`,
			"pkg/sample_test.go": `package sample
import "context"
func testOnly(ctx context.Context, x *h) {
	_ = x.Call(ctx, "pane.close", nil, nil)
}
`,
			"pkg/testdata/fixture.go": `package fixture
// Intentionally direct call and non-building fixture in Go testdata must be skipped.
func fixture() { x.Call(ctx, "pane.close", nil, nil)
`,
		})
		violations, err := findDirectHerdrWrites(root)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})
}
