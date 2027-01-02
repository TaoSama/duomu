package duomu

import (
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Everything a model wrote, or that was assembled from its answers.
var kbGeneratedTables = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+(kb_entity_meta|kb_generated|kb_project_log|kb_topic_points|kb_topic_pending|kb_compress_projects|kb_dedupe_verdicts)\b`)

var kbVisibilityChecks = regexp.MustCompile(`^(kbUsableMetaSQL|kbSummaryUsable|kbDerivedVisibleSQL|kbVisibleProjectLog|kbTopicMetadataVisibleSQL|kbLoadSourceAccess|kbDedupeEligible|visible)$`)

// kbGeneratedTextReaders maps "function table" to the places it is read, and
// tells which functions apply a visibility condition.
func kbGeneratedTextReaders(t *testing.T) (map[string][]string, map[string]bool) {
	t.Helper()
	found, checks := map[string][]string{}, map[string]bool{}
	fs, files := kbParseSources(t)
	for _, f := range files {
		file := fs.Position(f.Pos()).Filename
		for _, decl := range f.Decls {
			name := ""
			switch d := decl.(type) {
			case *ast.FuncDecl:
				name = d.Name.Name
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok && name == "" {
						name = v.Names[0].Name
					}
				}
			}
			add := func(what string, pos token.Pos) {
				key := name + " " + what
				if !slices.Contains(found[key], fs.Position(pos).String()) {
					found[key] = append(found[key], fs.Position(pos).String())
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					if kbVisibilityChecks.MatchString(x.Name) {
						checks[name] = true
					}
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						for _, m := range kbGeneratedTables.FindAllStringSubmatch(x.Value, -1) {
							add(strings.ToLower(m[1]), x.Pos())
						}
					}
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "readText" || strings.HasPrefix(file, "kb") && sel.Sel.Name == "ReadFile") {
						add("file", x.Pos())
					}
					if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "loadKBEntityMeta" {
						add("kb_entity_meta", x.Pos())
					}
				}
				return true
			})
		}
	}
	return found, checks
}

// TestKBGeneratedTextHasOneWayIn lists every function that touches stored
// model text and why it may. Text for a page, the search or a prompt comes from
// usableSummary, kbReadMeta or a join on kbUsableMetaSQL; the other tables have
// one checked reader each. A new name here needs the same review: what happens
// to the text once a source is hidden, split off or forgotten?
func TestKBGeneratedTextHasOneWayIn(t *testing.T) {
	const checked = "checks visibility itself" // must use one of kbVisibilityChecks
	registry := map[string]map[string]string{
		"file": {
			checked:                      "usableSummary",
			"compares, never returns it": "topicSummaryFileCurrent ensureObjectFileCurrent quotedReason",
			"written by people":          "readNote",
			"not model text":             "readText readJSON appendText handlesKey readKBOwnerRecord",
		},
		"kb_entity_meta": {
			checked: "kbReadMeta detailedLinks listVisiblePage kbTopTags kbKnownProjects kbKnownTopics renderPersonSummary kbGenerationProjects kbLoadDedupeProjects kbGroupUnits",
			"schema, locks and scheduling fields only": "kbSchema kbHumanTopic restoreLockedFields enrichEntryViews purgeForgottenProfile rollingCompressNews buildProjectRefreshInput" +
				" kbProjectPartialSummary shouldAdvanceReingestWatermarkTx repairKBCompressBacklogTx scheduleGeneration scheduleProjectRefresh scheduleProjectTopicDistillMode processJob kbTopicSourceAlreadyCoveredTx kbResetSourceTopicDistillTx",
			"compares names, never returns them":                      "kbFindTopicByNormTx loadKBGroupLibrary",
			"the note is rendered again with the points and compared": "kbSearch reconcileDerivedTopics",
			"writes the row back; the archive stays retired if it was": "loadKBEntityMeta applyKBCompressPeopleTx applyProjects applyTopicMerge evolveCompressedProjectsTx fileTopicPointListTx" +
				" kbRebuildTopicDerivedTx mergeObjects promoteSingleTopicCandidate saveKBTopicPointsTx syncChatPeopleScoresTx unmerge",
			"clears generated fields":   "invalidateTx kbSanitizeStoredMetaTx kbInvalidateTopicsTx kbForgetSourceDerivedTx",
			"one-off format conversion": "migrateLegacyContributionsToB1B2 rollbackLegacyContributionsB1B2 migrateKBProjectLogDistilled",
		},
		"kb_generated": {
			checked:                     "kbContributionWindow kbSearch",
			"which, not what":           "loadKBGroupLibrary kbSchema kbTopicFallback kbTopicSupport kbTopicRefsSQL kbTopicLineage kbTopicsCiting kbTopicCurrentBody kbProfilesCiting kbForgetProfilesTx pruneStaleGenerationNodes reconcileDerivedTopics migrateKBNoteRetention",
			"deletes":                   "kbRestartGenerationTx kbForgetMixedRowsTx kbForgetSourceDerivedTx kbReplaceLaneContributionsTx",
			"one-off format conversion": "migrateLegacyContributionsToB1B2",
		},
		"kb_project_log": {
			checked: "kbProjectLogRowsAfter kbEntryTimeline kbDerivedVisibleSQL kbGroupUnits",
			"which, not what": "loadKBGroupLibrary kbSchema kbAppendProjectLogWithDistilledTx kbAutoPruneGuards kbDependentSources kbMixedRowsSQL kbProfilesCiting kbForgetProfilesTx foldedProfiles fileTopicPointListTx" +
				" kbResetSourceTopicDistillTx kbRestartGenerationTx kbSplitProfilesTx mergeObjects scheduleProjectTopicDistillMode",
			"deletes":                   "kbForgetMixedRowsTx kbForgetSourceDerivedTx unmerge",
			"one-off format conversion": "migrateLegacyContributionsToB1B2 rollbackLegacyContributionsB1B2 migrateKBProjectLogDistilled",
		},
		"kb_topic_points": {
			checked:                             "kbLoadTopicViews kbTopicMetadataVisibleSQL kbSupportedPoint kbLoadAllLiveTopicPointsTx",
			"every caller filters or stores it": "loadKBTopicPoints",
			"which, not what":                   "kbSchema kbHasPoints kbAutoPruneGuards kbRestartGenerationTx kbTopicLineage kbTopicsCiting kbTopicSourceAccess kbTopicTitleAllowed kbTrackTopicRepairsTx reconcileDerivedTopics",
			"deletes or rewrites":               "kbForgetSourceDerivedTx saveKBTopicPointsTx unmerge",
			"one-off format conversion":         "migrateLegacyContributionsToB1B2 rollbackLegacyContributionsB1B2",
		},
		"kb_topic_pending": {
			checked:                             "scheduleTopicMerges kbLoadAllLiveTopicPendingTx",
			"every caller filters or stores it": "loadKBTopicPending",
			"which, not what":                   "kbSchema kbAutoPruneGuards kbMixedRowsSQL kbForgetProfilesTx kbTopicFallback kbTopicSupport kbTopicRefsSQL kbTopicLineage kbTopicsCiting kbTopicSourceAccess",
			"deletes":                           "applyTopicMerge fileTopicPointListTx promoteSingleTopicCandidate kbForgetMixedRowsTx kbForgetSourceDerivedTx kbRestartGenerationTx",
		},
		"kb_compress_projects": {
			"only for the input it was made from": "projectCandidates",
			"which, not what":                     "kbSchema scheduleGeneration",
			"deletes":                             "kbRestartGenerationTx storeKBCompressedProjects",
		},
		"kb_dedupe_verdicts": {
			"the reason is never shown or sent":                              "kbLoadDedupeVerdicts",
			"reads only the split flag people set, compares it and drops it": "dedupePass",
			"deletes": "kbForgetSourceDerivedTx",
		},
	}
	found, checks := kbGeneratedTextReaders(t)
	for what, reasons := range registry {
		for reason, names := range reasons {
			for _, name := range strings.Fields(names) {
				key := name + " " + what
				if len(found[key]) == 0 {
					t.Errorf("obsolete registration of %s for %s (%s)", name, what, reason)
				}
				if reason == checked && !checks[name] {
					t.Errorf("%s reads %s without a visibility condition", name, what)
				}
				delete(found, key)
			}
		}
	}
	for key, at := range found {
		t.Errorf("%s is read outside the checked way in, at %v", key, at)
	}
}
