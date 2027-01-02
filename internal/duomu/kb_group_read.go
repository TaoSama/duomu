package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// A colleague's assistant may read documents and code the owner can open, a
// page at a time. What it gets passed the same list and the same model as what
// a search returns.
const (
	kbGroupReadPath    = "/api/super/kb/group/read"
	kbGroupReadTime    = 60 * time.Second
	kbGroupReadReserve = 5 * time.Second // to answer and record after the checks
	larkNotInWiki      = "131014"        // a document that has no page in a wiki
)

// kbGroupReadRequest asks for one of a document, a file or directory, places in
// the code, or repositories.
type kbGroupReadRequest struct {
	Doc, Repo, Path, Find, Repos string
	From                         int
}

func newKBGroupReadRequest(q url.Values) (in kbGroupReadRequest, ok bool) {
	get := func(name string) string { return strings.TrimSpace(q.Get(name)) }
	in = kbGroupReadRequest{Doc: get("doc"), Repo: strings.Trim(strings.TrimPrefix(get("repo"), codeWebURL()), "/"),
		Path: get("path"), Find: clipRunesExact(get("find"), kbGroupQueryRunes), Repos: clipRunesExact(get("repos"), kbGroupQueryRunes)}
	if from := get("from"); from != "" {
		n, err := strconv.Atoi(from)
		if err != nil || n < 0 || n >= kbGroupPartsMax || n%kbGroupPageParts != 0 {
			return in, false
		}
		in.From = n
	}
	if in.Path = path.Clean("/" + in.Path)[1:]; in.Path == "" {
		in.Path = "."
	}
	return in, in.Doc != "" || in.Repo != "" || in.Find != "" || in.Repos != ""
}

func (in kbGroupReadRequest) ask() kbGroupAsk {
	from := ""
	if in.From > 0 {
		from = fmt.Sprintf("（第 %d 页）", in.From/kbGroupPageParts+1)
	}
	switch {
	case in.Doc != "":
		return kbGroupAsk{"读文档", in.Doc + from}
	case in.Find != "":
		return kbGroupAsk{"搜代码", strings.TrimSpace(in.Find + " " + in.Repo)}
	case in.Repos != "":
		return kbGroupAsk{"找仓库", in.Repos}
	}
	return kbGroupAsk{"读代码", in.Repo + " " + in.Path + from}
}

// kbGroupText is what was read, before any of it is checked.
type kbGroupText struct {
	kbGroupPartsQuery
	withheld map[string]int // names withheld before retrieving code or checking its content
	kind     string
	cut      bool // there is more that wasn't read
}

func (s *Server) kbGroupRead(w http.ResponseWriter, r *http.Request) {
	in, ok := newKBGroupReadRequest(r.URL.Query())
	if !ok {
		writeKBGroupReply(w, kbGroupReply{})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), kbGroupReadTime)
	defer cancel()
	s.kbGroupAnswer(w, r, in.ask(), func(grant kbGroupGrant, cfg kbGroupSettings, allowed func() bool) (kbGroupReply, error) {
		// Unlike a search, this opens something as the owner: not before the
		// asker is known to be allowed.
		if !allowed() {
			return kbGroupReply{}, nil
		}
		return s.kbGroupReadChecked(ctx, in, cfg.Block, grant.groups)
	})
}

func (s *Server) kbGroupReadChecked(ctx context.Context, in kbGroupReadRequest, block []kbGroupBlock, groups map[string]string) (reply kbGroupReply, err error) {
	var text kbGroupText
	switch {
	case in.Doc != "":
		text, err = s.kbGroupDocument(ctx, in.Doc)
	case in.Find != "":
		text, err = s.kbGroupCodeHits(ctx, block, in.Find, in.Repo)
	case in.Repos != "":
		text, err = s.kbGroupRepos(ctx, block, in.Repos)
	default:
		text, err = s.kbGroupCode(ctx, block, in.Repo, in.Path)
	}
	if err != nil {
		return reply, err
	}
	reply.Withheld = text.withheld
	if len(reply.Withheld) != 0 && len(text.Parts) == 0 {
		return reply, nil
	}
	q, err := text.checkedQuery()
	if err != nil {
		return reply, err
	}
	if in.From >= len(q.Parts) {
		return reply, nil
	}
	// A continuation is itself information. Ask for the later verdicts
	// before deciding whether to advertise another page.
	q.Block, q.Groups, q.Upto = block, groups, len(q.Parts)
	deadline, _ := ctx.Deadline() // without one there is no time at all
	q.Within = time.Until(deadline) - kbGroupReadReserve
	checked, err := kbForGroup(ctx, s, "group-parts", q, (*kbEngine).kbGroupParts)
	if err != nil {
		return reply, err
	}
	if reply.Withheld == nil {
		reply.Withheld = map[string]int{}
	}
	if checked.Refused != "" {
		reply.Withheld[checked.Refused]++
		return reply, nil
	}
	if len(checked.Reasons) != q.Upto {
		return reply, errors.New("incomplete part verdicts")
	}
	// Public offsets count only allowed parts. Original positions stay in Shown.
	allowed := 0
	for i, reason := range checked.Reasons {
		if reason != "" {
			if allowed >= in.From {
				reply.Withheld[reason]++
			}
			continue
		}
		if allowed == in.From+kbGroupPageParts {
			reply.Next = allowed
			break
		}
		allowed++
		if allowed <= in.From {
			continue
		}
		if last := len(reply.Results) - 1; q.Whole && last >= 0 {
			reply.Results[last].Text += q.Parts[i].Text
			continue
		}
		reply.Results = append(reply.Results, q.Parts[i])
		reply.Shown = append(reply.Shown, kbGroupNote{Ref: fmt.Sprintf("%s 第 %d 段起", q.Parts[i].URL, i+1), Title: q.Parts[i].Title})
	}
	return reply, nil
}

func kbGroupTextParts(title, link, text string) []kbGroupResult {
	var parts []kbGroupResult
	for _, piece := range kbGroupPieces(text) {
		parts = append(parts, kbGroupResult{Title: title, Text: piece, URL: link})
	}
	return parts
}

// wholeLarkDocument is the document or sheet without the place in it a link
// names: a section or range alone wouldn't tell that the rest is about
// something listed.
func wholeLarkDocument(link string) (larkArtifactRef, bool) {
	ref, ok := parseLarkArtifact(link)
	if !ok {
		return ref, false
	}
	whole := ref.canonical
	u, err := url.Parse(ref.share.URL)
	if err != nil {
		return ref, false
	}
	if sheet := u.Query().Get("sheet"); sheet != "" {
		whole += "?" + url.Values{"sheet": {sheet}}.Encode()
	}
	return parseLarkArtifact(whole)
}

var (
	// Settings and notes of the owner's own, and what holds credentials.
	kbGroupHiddenRepoRe = regexp.MustCompile(`(?i)(?:^|[/_.-])(?:dotfiles?|memory|memories|secrets?|credentials?|passwords?)(?:$|[/_.-])`)
	kbGroupHiddenFileRe = regexp.MustCompile(`(?i)^(?:\.env.*|\.pgpass|\.htpasswd|kubeconfig.*|id_(?:rsa|dsa|ecdsa|ed25519).*)$` +
		`|\.(?:pem|key|p12|pfx|jks|keystore|kdbx|ovpn|mobileprovision)$|(?:^|[_.-])(?:secrets?|credentials?|passwords?|passwd|tokens?)(?:$|[_.-])`)
)

func kbGroupHiddenFile(name string) bool {
	if credentialPath(name) {
		return true
	}
	for part := range strings.SplitSeq(name, "/") {
		if kbGroupHiddenFileRe.MatchString(part) {
			return true
		}
	}
	return false
}

func codeRepoURL(repo string) string { return codeWebURL() + repo }

func (s *Server) kbGroupCode(ctx context.Context, block []kbGroupBlock, repo, file string) (text kbGroupText, err error) {
	policy, err := newKBGroupPolicy(block)
	if err != nil {
		return text, err
	}
	text.Names = kbGroupCodeNames(repo, file)
	if text.withholdsCode(policy, repo, file) {
		return text, nil
	}
	var out struct {
		File codeEntry `json:"file"`
	}
	if err := s.codeRead(ctx, "repo file", map[string]string{"--repo": repo, "--path": file}, &out); err != nil {
		return text, err
	}

	title := strings.TrimSuffix(repo+"/"+file, "/.")
	if out.File.Type != codeEntryDir {
		content, err := out.File.text()
		if err != nil {
			return text, err
		}
		text.kind = codeEntryFile
		text.Parts = kbGroupTextParts(title, codeRepoURL(repo), content)
		return text, nil
	}
	var names strings.Builder
	for _, entry := range out.File.Entries {
		if entry.Type != codeEntryDir && entry.Type != codeEntryFile {
			return text, errors.New("unknown directory entry")
		}
		// One name on the list leaves out its line, not the names around it.
		if text.withholdsCode(policy, repo, path.Join(file, entry.Name)) {
			continue
		}
		names.WriteString(entry.Name)
		if entry.Type == codeEntryDir {
			names.WriteByte('/')
		}
		names.WriteByte('\n')
	}
	text.kind, text.cut = codeEntryDir, out.File.Truncated || out.File.TooLarge
	text.Parts = kbGroupTextParts(title, codeRepoURL(repo), names.String())
	return text, nil
}

func (s *Server) kbGroupCodeHits(ctx context.Context, block []kbGroupBlock, words, repo string) (text kbGroupText, err error) {
	policy, err := newKBGroupPolicy(block)
	if err != nil {
		return text, err
	}
	flags := map[string]string{"--query": words, "--limit": codeSearchHits}
	if repo != "" {
		if text.withholdsCode(policy, repo, ".") {
			return text, nil
		}
		flags["--repo-filter"] = "^" + regexp.QuoteMeta(repo) + "$"
	}
	var out struct {
		Matches []codeHit `json:"matches"`
	}
	if err := s.codeRead(ctx, "search code", flags, &out); err != nil {
		return text, err
	}
	text.kind = kbGroupCodeHit
	for _, hit := range out.Matches {
		if hit.NotPermitted || text.withholdsCode(policy, hit.Repo, hit.Path) {
			continue
		}
		var lines strings.Builder
		for _, line := range hit.Lines {
			fmt.Fprintf(&lines, "%s\n", line.Text)
		}
		text.Parts = append(text.Parts, kbGroupResult{Title: hit.Repo + " " + hit.Path,
			Text: lines.String(), URL: codeRepoURL(hit.Repo)})
	}
	return text, nil
}

func (s *Server) kbGroupRepos(ctx context.Context, block []kbGroupBlock, words string) (text kbGroupText, err error) {
	policy, err := newKBGroupPolicy(block)
	if err != nil {
		return text, err
	}
	var out struct {
		Repositories []codeRepo `json:"Repositories"`
	}
	if err := s.codeRead(ctx, "repo list", map[string]string{"--query": words, "--page-size": codeSearchHits}, &out); err != nil {
		return text, err
	}
	text.kind = kbGroupRepository
	for _, repo := range out.Repositories {
		if text.withholdsCode(policy, repo.Path, ".") {
			continue
		}
		text.Parts = append(text.Parts, kbGroupResult{Title: repo.Path,
			Text: repo.Description, URL: codeRepoURL(repo.Path)})
	}
	return text, nil
}

func kbGroupCodeNames(repo, file string) []string {
	names := []string{repo}
	names = append(names, strings.Split(repo, "/")...)
	if file != "." {
		names = append(names, file)
		if strings.Contains(file, "/") {
			names = append(names, strings.Split(file, "/")...)
		}
	}
	return names
}

// Record only a reason, even when a name was rejected before opening the repository.
func (text *kbGroupText) withholdsCode(p *kbGroupPolicy, repo, file string) bool {
	var reason string
	switch {
	case !codeRepoOK(repo):
		reason = kbGroupUnknownOrigin
	case kbGroupHiddenRepoRe.MatchString(repo) || kbGroupHiddenFile(file):
		reason = kbGroupSecret
	default:
		reason = p.withhold(&kbGroupUnit{kbGroupResult: kbGroupResult{Text: file}, kbGroupOrigin: kbGroupOrigin{names: kbGroupCodeNames(repo, file)}})
	}
	if reason == "" {
		return false
	}
	if text.withheld == nil {
		text.withheld = map[string]int{}
	}
	text.withheld[reason]++
	return true
}

const (
	kbGroupCodeHit    = "code_hit"
	kbGroupRepository = "repository"
)

// Every read passes here before any part can be sent to the knowledge base.
// Only a known, complete result has a policy for splitting and checking it.
func (text kbGroupText) checkedQuery() (kbGroupPartsQuery, error) {
	q := text.kbGroupPartsQuery
	switch text.kind {
	case "docx", "sheet":
		q.Whole = true
	case codeEntryFile:
		q.Whole, q.Code = true, true
	case codeEntryDir, kbGroupCodeHit:
		q.Code = true
	case kbGroupRepository:
	default:
		return kbGroupPartsQuery{}, errors.New("unsupported shared content")
	}
	if text.cut || len(q.Parts) > kbGroupPartsMax {
		return kbGroupPartsQuery{}, errors.New("partial shared content")
	}
	for _, part := range q.Parts {
		if utf8.RuneCountInString(part.Text) > kbGroupPartRunes {
			return kbGroupPartsQuery{}, errors.New("incomplete search result")
		}
	}
	return q, nil
}
