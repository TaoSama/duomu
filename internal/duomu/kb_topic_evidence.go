package duomu

import (
	"fmt"
	"slices"
)

// kbProjectTopicPoint is the common map, summary and merge projection.
// A merged sentence is trustworthy only while every source remains visible.
// Otherwise rebuild from candidates captured before the merge model ran.
func kbProjectTopicPoint(p kbStoredTopicPoint, usable func(kbMapSourceRef) bool) []kbStoredTopicPoint {
	if kbPointSourcesAllVisible(p.Sources, usable) {
		return []kbStoredTopicPoint{p}
	}
	var out []kbStoredTopicPoint
	for i, ref := range p.Sources {
		if ref.ID == "" || !usable(ref) || !ref.hasEvidence() {
			continue
		}
		e := ref.Evidence
		// Cite all of the visible archives supporting an identical claim.
		j := slices.IndexFunc(out, func(other kbStoredTopicPoint) bool {
			return other.Kind == e.Kind && other.Text == e.Text && other.Why == e.Why && slices.Equal(other.Path, e.Path)
		})
		if j >= 0 {
			out[j].Sources = append(out[j].Sources, ref)
			out[j].When = max(out[j].When, e.When)
			continue
		}
		out = append(out, kbStoredTopicPoint{
			ID: fmt.Sprintf("%s.%d", p.ID, i+1), Kind: e.Kind, Path: e.Path, Text: e.Text, Why: e.Why, When: e.When,
			Sources: []kbMapSourceRef{ref}, projected: true,
		})
	}
	return out
}

func (ref kbMapSourceRef) hasEvidence() bool {
	return ref.Evidence != nil && ref.Evidence.Text != ""
}

// Permanent removal discards the old wording. Keep independent evidence for
// every surviving source, including those temporarily unavailable today.
func kbSurvivingEvidence(p kbStoredTopicPoint, removed map[string]bool) []kbStoredTopicPoint {
	out := kbProjectTopicPoint(p, func(r kbMapSourceRef) bool { return !removed[r.ID] })
	for i := range out {
		out[i].projected = false
	}
	return out
}

func kbSourceIDs(refs []kbMapSourceRef, match func(kbMapSourceRef) bool) map[string]bool {
	ids := map[string]bool{}
	for _, r := range refs {
		if match(r) {
			ids[r.ID] = true
		}
	}
	return ids
}
