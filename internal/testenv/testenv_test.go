package testenv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const testEnvImportPath = "github.com/TaoSama/duomu/internal/testenv"

func TestMain(m *testing.M) {
	cleanup := Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestSelfIsolated(t *testing.T) {
	AssertIsolated(t)
}

func TestChildProcessReceivesNoLiveTokens(t *testing.T) {
	if os.Getenv("DUOMU_TEST_CHILD_PROBE") == "1" {
		AssertIsolated(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestChildProcessReceivesNoLiveTokens$")
	cmd.Env = append(os.Environ(), "DUOMU_TEST_CHILD_PROBE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child probe failed: %v\n%s", err, out)
	}
}

type listedPackage struct {
	Dir          string   `json:"Dir"`
	ImportPath   string   `json:"ImportPath"`
	Imports      []string `json:"Imports"`
	TestGoFiles  []string `json:"TestGoFiles"`
	XTestGoFiles []string `json:"XTestGoFiles"`
}

func listRepoPackages(t *testing.T) []listedPackage {
	t.Helper()
	cmd := exec.Command("go", "list", "-json", "./...")
	cmd.Dir = repoRoot(t)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -json ./...: %v", err)
	}
	var pkgs []listedPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg listedPackage
		if err := dec.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate go.mod")
		}
		dir = parent
	}
}

// verifyPackageIsolation checks that:
//  1. No non-test package imports internal/testenv (stays strictly test-only).
//  2. Every package with Go tests defines TestMain calling testenv.Isolate.
func verifyPackageIsolation(pkgs []listedPackage) []string {
	var problems []string
	for _, pkg := range pkgs {
		for _, imp := range pkg.Imports {
			if imp == testEnvImportPath {
				problems = append(problems, fmt.Sprintf("%s: non-test code must not import %s", pkg.ImportPath, testEnvImportPath))
			}
		}
		testFiles := append(append([]string(nil), pkg.TestGoFiles...), pkg.XTestGoFiles...)
		if len(testFiles) == 0 {
			continue
		}
		isSelf := pkg.ImportPath == testEnvImportPath
		if ok, reason := packageHasIsolatedTestMain(pkg.Dir, testFiles, isSelf); !ok {
			problems = append(problems, fmt.Sprintf("%s: %s", pkg.ImportPath, reason))
		}
	}
	return problems
}

func packageHasIsolatedTestMain(dir string, testFiles []string, isSelf bool) (bool, string) {
	fset := token.NewFileSet()
	foundTestMain := false
	for _, name := range testFiles {
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return false, fmt.Sprintf("parse %s: %v", name, err)
		}
		aliases, dotImported := testEnvImportAliases(file)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != "TestMain" || fn.Body == nil {
				continue
			}
			foundTestMain = true
			if callsIsolate(fn.Body, aliases, dotImported || isSelf) {
				return true, ""
			}
			return false, fmt.Sprintf("TestMain in %s does not call testenv.Isolate", name)
		}
	}
	if !foundTestMain {
		return false, "missing TestMain calling testenv.Isolate"
	}
	return false, "TestMain does not call testenv.Isolate"
}

func testEnvImportAliases(file *ast.File) (aliases map[string]bool, dotImported bool) {
	aliases = map[string]bool{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != testEnvImportPath {
			continue
		}
		if spec.Name == nil {
			aliases["testenv"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
			// Blank import cannot invoke Isolate.
		case ".":
			dotImported = true
		default:
			aliases[spec.Name.Name] = true
		}
	}
	return aliases, dotImported
}

func callsIsolate(body *ast.BlockStmt, aliases map[string]bool, allowUnqualified bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if ident, ok := fun.X.(*ast.Ident); ok && aliases[ident.Name] && fun.Sel.Name == "Isolate" {
				found = true
				return false
			}
		case *ast.Ident:
			if allowUnqualified && fun.Name == "Isolate" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// TestAllTestPackagesEnforceTestEnvIsolation ensures every Go package in the
// repository that has tests wires testenv.Isolate in TestMain, and that no
// production package imports internal/testenv.
func TestAllTestPackagesEnforceTestEnvIsolation(t *testing.T) {
	pkgs := listRepoPackages(t)
	if len(pkgs) == 0 {
		t.Fatal("expected at least one Go package in repository")
	}
	if problems := verifyPackageIsolation(pkgs); len(problems) > 0 {
		t.Fatalf("Go test isolation check failed:\n- %s", strings.Join(problems, "\n- "))
	}
}

func TestVerifyPackageIsolationDetectsMissingWiring(t *testing.T) {
	writePkg := func(t *testing.T, name, src string) listedPackage {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "sample_test.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		return listedPackage{
			Dir:         dir,
			ImportPath:  "github.com/TaoSama/duomu/internal/" + name,
			TestGoFiles: []string{"sample_test.go"},
		}
	}

	cases := []struct {
		name    string
		pkg     listedPackage
		wantErr string
	}{
		{
			name: "missing TestMain",
			pkg: writePkg(t, "notestmain", `package notestmain
import "testing"
func TestOne(t *testing.T) {}
`),
			wantErr: "missing TestMain calling testenv.Isolate",
		},
		{
			name: "TestMain without Isolate call",
			pkg: writePkg(t, "noisolate", `package noisolate
import (
	"os"
	"testing"
)
func TestMain(m *testing.M) {
	// testenv.Isolate() commented out must still fail
	os.Exit(m.Run())
}
`),
			wantErr: "does not call testenv.Isolate",
		},
		{
			name: "TestMain with valid aliased Isolate call",
			pkg: writePkg(t, "goodalias", `package goodalias
import (
	"os"
	"testing"
	iso "github.com/TaoSama/duomu/internal/testenv"
)
func TestMain(m *testing.M) {
	cleanup := iso.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
`),
			wantErr: "",
		},
		{
			name: "non-test import rejected",
			pkg: listedPackage{
				Dir:        t.TempDir(),
				ImportPath: "github.com/TaoSama/duomu/internal/prod",
				Imports:    []string{testEnvImportPath},
			},
			wantErr: "non-test code must not import",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problems := verifyPackageIsolation([]listedPackage{tc.pkg})
			if tc.wantErr == "" {
				if len(problems) != 0 {
					t.Fatalf("unexpected problems: %v", problems)
				}
				return
			}
			if len(problems) == 0 || !strings.Contains(problems[0], tc.wantErr) {
				t.Fatalf("problems = %v, want substring %q", problems, tc.wantErr)
			}
		})
	}
}
