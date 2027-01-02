package duomu

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A document or a file is given in parts: what the rules or the model withhold
// is left out, the rest is not lost. One about something on the owner's list is
// not given at all.
const (
	kbGroupPartRunes    = 1500
	kbGroupPageParts    = 16
	kbGroupPartsMax     = 160 // what is behind them can't be read
	kbGroupReadBatch    = 8
	kbGroupReadMarkDays = 30
	kbGroupSeamRunes    = 200
	kbGroupAccountsMax  = 2 // more account numbers than this make a list of people
	kbGroupAccountList  = "账号名单"
	kbGroupReadUnread   = "模型没查成"
)

var (
	kbGroupAccountRe  = regexp.MustCompile(`\b[1-9]\d{14,18}\b`)
	kbGroupLoopbackRe = regexp.MustCompile(`\b127\.0\.0\.1\b`)
	kbGroupAtRe       = regexp.MustCompile(`(?m)^(\s*(?:- )?)@`)
)

// Keep whole lines together. Inside a long paragraph, prefer a sentence
// ending or space and keep the separator so the parts join without loss.
func kbGroupPieces(text string) []string {
	var pieces []string
	var piece strings.Builder
	size := 0
	flush := func() {
		if size > 0 {
			pieces = append(pieces, piece.String())
			piece.Reset()
			size = 0
		}
	}
	for line := range strings.Lines(text) {
		n := utf8.RuneCountInString(line)
		if size+n > kbGroupPartRunes {
			flush()
		}
		if n > kbGroupPartRunes {
			rest := []rune(line)
			for len(rest) > kbGroupPartRunes {
				end := kbGroupPartRunes
				for i := end; i > 0; i-- {
					if r := rest[i-1]; unicode.IsSpace(r) || strings.ContainsRune("。！？.!?", r) {
						end = i
						break
					}
				}
				pieces = append(pieces, string(rest[:end]))
				rest = rest[end:]
			}
			pieces = append(pieces, string(rest))
			continue
		}
		piece.WriteString(line)
		size += n
	}
	flush()
	return pieces
}

// kbGroupPartsQuery asks the computer with the knowledge base which parts may
// be given.
type kbGroupPartsQuery struct {
	Block  []kbGroupBlock    `json:"block"`
	Groups map[string]string `json:"groups"`
	IDs    []string          `json:"ids"`   // the documents they are from, as kbGroupBlock.target
	Names  []string          `json:"names"` // what else it is known by, beside each title
	Parts  []kbGroupResult   `json:"parts"`
	Upto   int               `json:"upto"`  // how many the model has to look at
	Whole  bool              `json:"whole"` // the parts make one text
	Code   bool              `json:"code"`
	Within time.Duration     `json:"within"`
}

type kbGroupPartsReply struct {
	Refused string   `json:"refused"` // why none is given
	Reasons []string `json:"reasons"` // for each part, "" allows it; short of Upto if time ran out
}

// withholdParts applies the rules that need no model. The end of one part and
// the start of the next are looked at together, as a secret may lie across.
func (p *kbGroupPolicy) withholdParts(in kbGroupPartsQuery) []string {
	reasons := make([]string, len(in.Parts))
	// Links and captions on omitted resources still participate in the
	// whole-document check, including links to previously withheld documents.
	if in.Whole && !in.Code && len(reasons) > 0 {
		// Identifiers still need known credential, exact-name, mention and
		// withheld-document checks. Only the random-string heuristic is inapplicable.
		names := slices.Clone(in.Names)
		for _, id := range in.IDs {
			value := strings.TrimPrefix(id, kbGroupDocKeyPrefix)
			if daySummaryKnownSecret(value) {
				reasons[0] = kbGroupSecret
				return reasons
			}
			names = append(names, value)
		}
		metadata := strings.Join(in.Names, "\n")
		if reason := p.withhold(&kbGroupUnit{kbGroupResult: kbGroupResult{Text: metadata}, kbGroupOrigin: kbGroupOrigin{names: names, ids: in.IDs}}); reason != "" {
			reasons[0] = reason
			return reasons
		}
	}
	check := func(r kbGroupResult) string {
		r.Text = kbGroupLoopbackRe.ReplaceAllString(r.Text, "localhost")
		if in.Code { // an annotation, not someone spoken to
			r.Text = kbGroupAtRe.ReplaceAllString(r.Text, "$1")
		}
		if reason := p.withhold(&kbGroupUnit{kbGroupResult: r, kbGroupOrigin: kbGroupOrigin{ids: in.IDs, names: append(slices.Clone(in.Names), r.Title)}}); reason != "" {
			return reason
		}
		accounts := kbGroupAccountRe.FindAllString(r.Text, -1)
		slices.Sort(accounts)
		if len(slices.Compact(accounts)) > kbGroupAccountsMax {
			return kbGroupAccountList
		}
		return ""
	}
	for i, part := range in.Parts {
		reasons[i] = check(part)
		if i == 0 || !in.Whole {
			continue
		}
		before, after := []rune(in.Parts[i-1].Text), []rune(part.Text)
		seam := part
		seam.Text = string(before[max(0, len(before)-kbGroupSeamRunes):]) + string(after[:min(len(after), kbGroupSeamRunes)])
		if reason := check(seam); reason != "" {
			reasons[i-1], reasons[i] = orStr(reasons[i-1], reason), orStr(reasons[i], reason)
		}
	}
	return reasons
}

// kbGroupParts checks parts in order, for as long as it has time. The model's
// answers are kept by content, so the next page or question goes on from there.
func (e *kbEngine) kbGroupParts(ctx context.Context, in kbGroupPartsQuery) (reply kbGroupPartsReply, err error) {
	policy, err := newKBGroupPolicy(in.Block)
	if err != nil {
		return reply, err
	}
	in.Upto = min(max(in.Upto, 0), len(in.Parts))
	units, err := kbGroupUnits(ctx, e.db, e.clock(), policy, func(ref string) string { return in.Groups[ref] })
	if err != nil {
		return reply, err
	}
	// From here on the policy also knows the documents the search withholds.
	if _, err := e.kbGroupVerdict(ctx, policy, units); err != nil {
		return reply, err
	}
	for _, id := range in.IDs {
		if token, ok := strings.CutPrefix(id, kbGroupDocKeyPrefix); ok && slices.Contains(policy.tokens, token) {
			return kbGroupPartsReply{Refused: kbGroupHiddenDocument}, nil
		}
	}
	needed := in
	needed.Parts = in.Parts[:in.Upto]
	if in.Whole {
		needed = in // a refusal on the last page also applies to the first
	}
	reasons := policy.withholdParts(needed)
	// A locally withheld part cannot be sent to the model. It could also
	// contain a refusal for the whole document, so never release its siblings.
	if in.Whole {
		for _, reason := range reasons {
			if reason != "" {
				return kbGroupPartsReply{Refused: reason}, nil
			}
		}
	}
	checking, cancel := context.WithTimeout(ctx, in.Within)
	defer cancel()
	done, err := e.kbGroupReadReasons(checking, policy, in, reasons)
	if ctx.Err() != nil {
		return reply, ctx.Err()
	}
	if err != nil {
		return reply, err
	}
	reasons = reasons[:done]
	if in.Whole {
		for _, reason := range reasons {
			if reason == kbGroupReadUnread || reason == kbGroupModelReason("blocked") || reason == kbGroupModelReason("confidential") {
				return kbGroupPartsReply{Refused: reason}, nil
			}
		}
	}
	return kbGroupPartsReply{Reasons: reasons[:min(done, in.Upto)]}, nil
}

// kbGroupReadReasons fills in what the model says about the parts the rules let
// through, and returns how many parts from the first are settled.
func (e *kbEngine) kbGroupReadReasons(ctx context.Context, policy *kbGroupPolicy, in kbGroupPartsQuery, reasons []string) (int, error) {
	select {
	case e.group.reading <- struct{}{}:
		defer func() { <-e.group.reading }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	var todo []kbGroupTodo
	at := map[string][]int{} // identical parts share a single verdict
	cutoff := e.clock().AddDate(0, 0, -kbGroupReadMarkDays).Unix()
	for i := range reasons {
		if reasons[i] != "" {
			continue
		}
		u := &kbGroupUnit{kbGroupResult: in.Parts[i], kbGroupOrigin: kbGroupOrigin{names: in.Names}, ref: strconv.Itoa(i)}
		digest := u.digest(policy)
		var reason string
		switch err := e.db.QueryRowContext(ctx, `SELECT reason FROM kb_group_read_marks WHERE digest=? AND marked_at>=?`, digest, cutoff).Scan(&reason); {
		case err == nil:
			reasons[i] = kbGroupAnswered(reason)
		case errors.Is(err, sql.ErrNoRows):
			if len(at[digest]) == 0 {
				todo = append(todo, kbGroupTodo{kbGroupUnit: u, digest: digest})
			}
			at[digest] = append(at[digest], i)
		default:
			return 0, err
		}
	}
	if len(todo) == 0 {
		return len(reasons), nil
	}
	if !e.dedupeModelReady() || !e.canRun() {
		return at[todo[0].digest][0], errKBModelUnbound
	}
	for batch := range slices.Chunk(todo, kbGroupReadBatch) {
		answers, err := e.askGroupReasons(ctx, policy, batch)
		// What was refused before a failure needn't be asked again. Time may be up.
		if err := errors.Join(err, e.saveGroupReadMarks(context.WithoutCancel(ctx), batch, answers)); err != nil {
			return at[batch[0].digest][0], fmt.Errorf("check for colleagues: %w", err)
		}
		for _, u := range batch {
			reason, ok := answers[u.ref]
			verdict := kbGroupAnswered(reason)
			if !ok {
				verdict = kbGroupReadUnread
			}
			for _, i := range at[u.digest] {
				reasons[i] = verdict
			}
		}
	}
	return len(reasons), nil
}

// kbGroupAnswered is the reason for the log, "" if the model allows it.
func kbGroupAnswered(reason string) string {
	if reason == "" {
		return ""
	}
	return kbGroupModelReason(reason)
}

func (e *kbEngine) saveGroupReadMarks(ctx context.Context, batch []kbGroupTodo, answers map[string]string) error {
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := e.clock()
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_group_read_marks WHERE marked_at<?`, now.AddDate(0, 0, -kbGroupReadMarkDays).Unix()); err != nil {
		return err
	}
	for _, u := range batch {
		if reason, ok := answers[u.ref]; ok {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kb_group_read_marks(digest,reason,marked_at) VALUES(?,?,?)`, u.digest, reason, now.Unix()); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
