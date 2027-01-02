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

const minSmallModelOutputLimit = 1024

type smallModelLimitViolation struct {
	file   string
	line   int
	detail string
}

func (v smallModelLimitViolation) String() string {
	return fmt.Sprintf(
		"%s:%d: [no-small-model-low-limit] %s — use smallModelDefaultMaxTokens (or a named constant >= %d) so thinking models are not cut off",
		v.file, v.line, v.detail, minSmallModelOutputLimit,
	)
}

func collectDirIntConsts(files []*ast.File) map[string]int {
	consts := map[string]int{}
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
					if val, ok := positiveIntLiteral(vs.Values[i]); ok {
						consts[name.Name] = val
					}
				}
			}
		}
	}
	return consts
}

func positiveIntLiteral(expr ast.Expr) (int, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	v, err := strconv.ParseInt(lit.Value, 0, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return int(v), true
}

func resolveSmallLimitValue(expr ast.Expr, consts map[string]int) (val int, desc string, low bool) {
	if n, ok := positiveIntLiteral(expr); ok && n < minSmallModelOutputLimit {
		return n, fmt.Sprintf("hard-coded small maxTokens %d", n), true
	}
	if id, ok := expr.(*ast.Ident); ok {
		if n, exists := consts[id.Name]; exists && n > 0 && n < minSmallModelOutputLimit {
			return n, fmt.Sprintf("small maxTokens constant %s (%d)", id.Name, n), true
		}
	}
	return 0, "", false
}

func compositeTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	default:
		return ""
	}
}

func checkSmallModelLimitsInFile(fset *token.FileSet, file *ast.File, rel string, consts map[string]int) []smallModelLimitViolation {
	var out []smallModelLimitViolation
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			typeName := compositeTypeName(x.Type)
			if typeName != "smallModelCall" && typeName != "smallModelFallbackOpts" {
				return true
			}
			for _, elt := range x.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok || key.Name != "maxTokens" {
					continue
				}
				if _, desc, low := resolveSmallLimitValue(kv.Value, consts); low {
					pos := fset.Position(kv.Pos())
					out = append(out, smallModelLimitViolation{
						file:   rel,
						line:   pos.Line,
						detail: fmt.Sprintf("%s.%s uses %s", typeName, key.Name, desc),
					})
				}
			}
		case *ast.AssignStmt:
			if len(x.Lhs) != len(x.Rhs) {
				return true
			}
			for i, lhs := range x.Lhs {
				target := ""
				switch l := lhs.(type) {
				case *ast.Ident:
					if l.Name == "maxTokens" {
						target = "maxTokens"
					}
				case *ast.SelectorExpr:
					if l.Sel.Name == "maxTokens" {
						target = "maxTokens"
					}
				}
				if target == "" {
					continue
				}
				if _, desc, low := resolveSmallLimitValue(x.Rhs[i], consts); low {
					pos := fset.Position(x.Rhs[i].Pos())
					out = append(out, smallModelLimitViolation{
						file:   rel,
						line:   pos.Line,
						detail: fmt.Sprintf("assignment to %s uses %s", target, desc),
					})
				}
			}
		}
		return true
	})
	return out
}

func findSmallModelSmallLimits(root string) ([]smallModelLimitViolation, error) {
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

	var violations []smallModelLimitViolation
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
		consts := collectDirIntConsts(parsed)
		for i, file := range parsed {
			violations = append(violations, checkSmallModelLimitsInFile(fset, file, rels[i], consts)...)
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

// TestNoHardCodedSmallModelOutputLimit ensures non-test Go code never passes a
// small hard-coded maxTokens value (< 1024) to smallModelCall or
// smallModelFallbackOpts, or assigns one as a protocol fallback.
func TestNoHardCodedSmallModelOutputLimit(t *testing.T) {
	violations, err := findSmallModelSmallLimits(repoRoot(t))
	if err != nil {
		t.Fatalf("small-model limit guard scan failed: %v", err)
	}
	if len(violations) > 0 {
		lines := make([]string, len(violations))
		for i, v := range violations {
			lines[i] = v.String()
		}
		t.Fatalf("hard-coded small model output limits found:\n%s", strings.Join(lines, "\n"))
	}
}

func TestFindSmallModelSmallLimitsSamples(t *testing.T) {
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

	t.Run("rejects hard-coded small limits and small constants", func(t *testing.T) {
		root := writeFiles(t, map[string]string{
			"pkg/consts.go": `package sample
const tinyLimit = 160
`,
			"pkg/bad.go": `package sample
type smallModelCall struct { maxTokens int }
type smallModelFallbackOpts struct { maxTokens int }
func bad(maxTokens int) {
	_ = smallModelCall{maxTokens: 24}
	_ = smallModelFallbackOpts{maxTokens: 600}
	_ = smallModelCall{maxTokens: tinyLimit}
	if maxTokens <= 0 {
		maxTokens = 160
	}
}
`,
		})
		violations, err := findSmallModelSmallLimits(root)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(violations) != 4 {
			t.Fatalf("got %d violations, want 4: %v", len(violations), violations)
		}
	})

	t.Run("allows named constants >= 1024, variables, zero/unset, and test files", func(t *testing.T) {
		root := writeFiles(t, map[string]string{
			"pkg/consts.go": `package sample
const smallModelDefaultMaxTokens = 2048
`,
			"pkg/good.go": `package sample
type smallModelCall struct { maxTokens int }
type smallModelFallbackOpts struct { maxTokens int }
func good(limit int) {
	_ = smallModelCall{maxTokens: smallModelDefaultMaxTokens}
	_ = smallModelFallbackOpts{maxTokens: limit}
	_ = smallModelCall{maxTokens: 0}
	maxTokens := limit
	if maxTokens <= 0 {
		maxTokens = smallModelDefaultMaxTokens
	}
	_ = maxTokens
}
`,
			"pkg/sample_test.go": `package sample
func testOnly() {
	_ = smallModelCall{maxTokens: 24}
}
`,
		})
		violations, err := findSmallModelSmallLimits(root)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})
}
