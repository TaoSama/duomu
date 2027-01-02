package duomu

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Statements that change searchable text or make a title human-owned without
// going through a tracked helper.
const kbSQLOutput = "sql"

var kbSQLOutputs = regexp.MustCompile(`(?i)(UPDATE|INTO)\s+(search_docs|kb_note_owners)\b`)

// Routes are checked by TestKBVisibilityRouteInventory. Also catch new
// background model calls and persistent outputs, including new call sites in
// registered functions. An extra sink needs an explicit visibility review.
func TestKBBackgroundOutputRegistry(t *testing.T) {
	registry := map[string]string{
		"appendText":      "appendNote",
		"CompleteJSON":    "processJob generate judgeDuplicateProject tagPass projectCandidates rewriteProject generateProjectRefresh generateTopicMerge askGroupReasonsOnce",
		"upsertSearchDoc": "kbReturnArrivalsTx restore setPrivate storeGeneratedWithID indexObjectTx indexObjectTx rebuildKBAggregateTx upsertFeishuItemsTx indexItemTx rollbackLegacyContributionsB1B2 writePersonSummary applyKBCompressPeopleTx applyProjectRefresh rollbackPruneStaleNodes importLegacyKBIndex kbIndexTopicBodyTx",
		"writeText":       "mergeObjects writeItemSummary applyCompressBatch rebuildObjectFileForObject ensureObjectFileCurrent migrateLegacyContributionsToB1B2 migrateLegacyContributionsToB1B2 rollbackLegacyContributionsB1B2 writePersonSummary materializeProjectLog applyProjectRefresh writeJSON ensureRoot handlesKey applyTopicMerge applyTopicMerge writeTopicSummaries reconcileDerivedTopics",
	}
	registry[kbSQLOutput] = "appendNote migrateKBNoteRetention mergeObjects unmerge"
	remaining := map[string]int{}
	for sink, names := range registry {
		for _, name := range strings.Fields(names) {
			remaining[name+"."+sink]++
		}
	}
	files, err := filepath.Glob("kb*.go")
	if err != nil {
		t.Fatal(err)
	}
	fs := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && kbSQLOutputs.MatchString(lit.Value) {
					k := fn.Name.Name + "." + kbSQLOutput
					remaining[k]--
					if remaining[k] < 0 {
						t.Errorf("%s: unregistered KB output %s", fs.Position(lit.Pos()), k)
					}
				}
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var name string
				switch x := c.Fun.(type) {
				case *ast.Ident:
					name = x.Name
				case *ast.SelectorExpr:
					name = x.Sel.Name
				}
				if _, tracked := registry[name]; tracked {
					k := fn.Name.Name + "." + name
					remaining[k]--
					if remaining[k] < 0 {
						t.Errorf("%s: unregistered KB output %s", fs.Position(c.Pos()), k)
					}
				}
				return true
			})
		}
	}
	for k, n := range remaining {
		if n > 0 {
			t.Errorf("obsolete KB output registration %s (%d)", k, n)
		}
	}
}
