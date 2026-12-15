package duomu

import "testing"

func TestAutoPickBlockedCategoriesFailClosed(t *testing.T) {
	cases := []string{
		"是否购买并租用云真机？",
		"Delete the temporary data and reset the database?",
		"Send the report and publish it to the shared chat?",
		"是否修改长期规则与指令模板？",
		"Edit the prompt template and standing rules?",
	}
	for _, text := range cases {
		if reason := autoPickBlockedReason(text, []string{"继续", "暂停"}, "停止后续动作"); reason == "" {
			t.Errorf("high-risk text was schedulable: %q", text)
		}
	}
	if reason := autoPickBlockedReason("是否继续本地修清？", []string{"继续修清（推荐）", "先暂停"}, "停止后续改动；若已合入则新建本地还原提交并回报，不推送"); reason != "" {
		t.Fatalf("reversible local work was unexpectedly blocked: %s", reason)
	}
}

func TestAutoPickBlockedReasonAvoidsEnglishSubstringFalsePositives(t *testing.T) {
	options := []string{"继续修清（推荐）", "先暂停"}
	tests := []struct {
		name     string
		rollback string
		want     string
	}{
		{
			name:     "ablation e32347 round 1 current",
			rollback: "Stop the fix worker and discard or revert its new commits on the C-06 branch, returning the branch to the current reviewed state with nothing merged.",
		},
		{name: "currently", rollback: "Stop the fix worker; the branch is currently unmerged."},
		{name: "preset", rollback: "Stop the fix worker and use the preset local rollback plan."},
		{name: "different", rollback: "Stop the fix worker and choose the different local fix."},
		{
			name:     "ablation e26887 round 2 standalone reset",
			rollback: "Stop c05-redo-ccx and reset the fix branch to its round-3 commit, discarding the round-4 changes; nothing is merged or deployed.",
			want:     "deleting or overwriting data",
		},
		{
			name:     "ablation e32347 round 2 standalone reset",
			rollback: "Stop the fix worker and reset the C-06 branch to the current reviewed commit, discarding the new fix commits so the merge decision returns to its present state.",
			want:     "deleting or overwriting data",
		},
		{
			name:     "ablation e32982 round 1 standalone reset",
			rollback: "Stop techdebt-1208-c06 and reset the C-06 branch to the current round-6 reviewed commit, leaving main unchanged.",
			want:     "deleting or overwriting data",
		},
		{
			name:     "ablation e32982 round 2 standalone reset",
			rollback: "Stop worker techdebt-1208-c06 and reset the C-06 branch to its current head, discarding this round's commits; the main branch stays untouched.",
			want:     "deleting or overwriting data",
		},
		{name: "standalone rent", rollback: "Rent one cloud device for this run.", want: "spending or metered resources"},
		{name: "standalone reset", rollback: "Reset the database before continuing.", want: "deleting or overwriting data"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if reason := autoPickBlockedReason("是否继续本地修清？", options, test.rollback); reason != test.want {
				t.Fatalf("autoPickBlockedReason() = %q, want %q", reason, test.want)
			}
		})
	}
}
