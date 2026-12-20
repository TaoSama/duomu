package duomu

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

var allowedEvidenceExts = map[string]bool{
	".md":    true,
	".txt":   true,
	".log":   true,
	".json":  true,
	".csv":   true,
	".diff":  true,
	".patch": true,
}

var evidenceBlockedDirSegments = map[string]bool{
	".duomu":    true,
	".collie":   true,
	".claude":   true,
	".codex":    true,
	".agents":   true,
	".ssh":      true,
	".gnupg":    true,
	".aws":      true,
	".kube":     true,
	".git":      true,
	"keychains": true,
	"templates": true,
	"skills":    true,
	"rules":     true,
}

var evidenceBlockedSystemPrefixes = []string{
	"/etc",
	"/proc",
	"/sys",
	"/dev",
	"/boot",
	"/root",
	"/var/run",
	"/private/etc",
	"/private/var/db",
	"/System",
	"/Library/Keychains",
}

var evidenceSensitiveBaseNames = map[string]bool{
	"router.md":       true,
	"skill.md":        true,
	"claude.md":       true,
	"agents.md":       true,
	"gemini.md":       true,
	"instructions.md": true,
	"memory.md":       true,
	"settings.json":   true,
	"node.json":       true,
	"herd.db":         true,
	".gitconfig":      true,
	".zshrc":          true,
	".bashrc":         true,
	".profile":        true,
	".env":            true,
}

var evidenceSensitivePathTokens = map[string]bool{
	"mockup":      true,
	"mockups":     true,
	"preview":     true,
	"previews":    true,
	"comparison":  true,
	"draft":       true,
	"drafts":      true,
	"release":     true,
	"releases":    true,
	"deploy":      true,
	"deployment":  true,
	"instructions": true,
	"instruction": true,
	"secret":      true,
	"secrets":     true,
	"credential":  true,
	"credentials": true,
	"keystore":    true,
	"keystores":   true,
	"token":       true,
	"tokens":      true,
	"passwd":      true,
	"password":    true,
	"privatekey":  true,
}

var evidencePatchRuleTokens = map[string]bool{
	"rule":    true,
	"rules":   true,
	"skill":   true,
	"skills":  true,
	"prompt":  true,
	"prompts": true,
	"memory":  true,
	"router":  true,
}

func isEvidenceLinkLike(raw string) bool {
	value := strings.TrimSpace(raw)
	if value == "" {
		return false
	}
	if replyLinkMarkdown.MatchString(value) {
		return true
	}
	lower := strings.ToLower(value)
	return strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "ftp://") ||
		strings.HasPrefix(lower, "file://") ||
		strings.Contains(lower, "://")
}

func hasRawTraversalSegment(raw string) bool {
	file := strings.TrimSpace(raw)
	if !strings.HasPrefix(file, "/") {
		if _, rest, ok := strings.Cut(file, ":"); ok {
			file = rest
		}
	}
	if strings.Contains(file, "\\") {
		return true
	}
	for _, seg := range strings.Split(file, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func splitEvidenceTokens(segment string) []string {
	return strings.FieldsFunc(strings.ToLower(segment), func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || unicode.IsSpace(r)
	})
}

func checkEvidencePathLexical(cleanPath, ext string) error {
	if !allowedEvidenceExts[ext] {
		return &autoPickHardRejectError{
			gate: "evidence_extension_rejected",
			msg:  fmt.Sprintf("evidence file extension %q is not allowed (plain text reports only: .md, .txt, .log, .json, .csv, .diff, .patch)", ext),
		}
	}
	base := strings.ToLower(path.Base(cleanPath))
	if evidenceSensitiveBaseNames[base] || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") {
		return &autoPickHardRejectError{
			gate: "evidence_sensitive_path",
			msg:  fmt.Sprintf("evidence file %q is blocked as a sensitive config/rule file", base),
		}
	}
	isPatch := ext == ".patch" || ext == ".diff"
	for _, seg := range strings.Split(cleanPath, "/") {
		if seg == "" {
			continue
		}
		lowerSeg := strings.ToLower(seg)
		if evidenceBlockedDirSegments[lowerSeg] {
			return &autoPickHardRejectError{
				gate: "evidence_sensitive_path",
				msg:  fmt.Sprintf("evidence file path contains blocked directory %q", seg),
			}
		}
		if isPatch && lowerSeg == "memory" {
			return &autoPickHardRejectError{
				gate: "evidence_sensitive_path",
				msg:  "evidence patch/diff under memory directory is blocked",
			}
		}
		for _, tok := range splitEvidenceTokens(seg) {
			if evidenceSensitivePathTokens[tok] {
				return &autoPickHardRejectError{
					gate: "evidence_sensitive_path",
					msg:  fmt.Sprintf("evidence file path contains blocked keyword %q", tok),
				}
			}
			if isPatch && evidencePatchRuleTokens[tok] {
				return &autoPickHardRejectError{
					gate: "evidence_sensitive_path",
					msg:  fmt.Sprintf("evidence patch/diff contains blocked rule/prompt keyword %q", tok),
				}
			}
		}
	}
	return nil
}

// canonicalPath resolves symlinks when possible, falling back to resolving the
// longest existing ancestor so prefix checks stay consistent on symlinked home
// directories (e.g. /home/<user> -> /data00/home/<user>).
func canonicalPath(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	cur := cleaned
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(append([]string{resolved}, tail...)...)
		}
	}
}

func checkEvidenceBlockedPrefixes(target string, resolvePrefixes bool) error {
	for _, prefix := range evidenceBlockedSystemPrefixes {
		checkPrefix := prefix
		if resolvePrefixes {
			checkPrefix = canonicalPath(prefix)
		}
		if pathWithin(checkPrefix, target) || pathWithin(prefix, target) {
			return &autoPickHardRejectError{
				gate: "evidence_sensitive_path",
				msg:  fmt.Sprintf("evidence file under system path %q is blocked", prefix),
			}
		}
	}
	return nil
}

func validateLocalEvidencePath(file, duomuDir string) error {
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() {
		return &autoPickHardRejectError{
			gate: "evidence_missing_file",
			msg:  "evidence file must be an existing regular file",
		}
	}
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		return &autoPickHardRejectError{
			gate: "evidence_invalid_path",
			msg:  fmt.Sprintf("resolve evidence file symlinks: %v", err),
		}
	}
	resolved = filepath.Clean(resolved)
	resolvedExt := strings.ToLower(filepath.Ext(resolved))
	if err := checkEvidencePathLexical(filepath.ToSlash(resolved), resolvedExt); err != nil {
		return err
	}
	if err := checkEvidenceBlockedPrefixes(resolved, true); err != nil {
		return err
	}
	if duomuDir != "" {
		if pathWithin(canonicalPath(duomuDir), resolved) {
			return &autoPickHardRejectError{
				gate: "evidence_sensitive_path",
				msg:  "evidence file inside Duomu data directory is blocked",
			}
		}
	}
	allowedRoots := []string{}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		allowedRoots = append(allowedRoots, canonicalPath(home))
	}
	for _, tmp := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		if strings.TrimSpace(tmp) != "" {
			allowedRoots = append(allowedRoots, canonicalPath(tmp))
		}
	}
	for _, root := range allowedRoots {
		if pathWithin(root, resolved) {
			return nil
		}
	}
	return &autoPickHardRejectError{
		gate: "evidence_sensitive_path",
		msg:  "evidence file must reside under user home or temporary directory",
	}
}

func (s *Server) replyEvidenceFiles(origin string, paths []string) ([]replyFile, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if len(paths) > maxAutoPickEvidenceFiles {
		return nil, &autoPickHardRejectError{
			gate: "evidence_too_many",
			msg:  fmt.Sprintf("at most %d --evidence-file attachments are allowed per auto-pick card", maxAutoPickEvidenceFiles),
		}
	}
	duomuDir := ""
	if s.sup != nil {
		duomuDir = s.sup.dir
	}
	files := make([]replyFile, 0, len(paths))
	for i, raw := range paths {
		if isEvidenceLinkLike(raw) {
			return nil, &autoPickHardRejectError{
				gate: "evidence_link_rejected",
				msg:  fmt.Sprintf("--evidence-file %d: external or shared document links are not allowed; use --file (manual decision)", i+1),
			}
		}
		if hasRawTraversalSegment(raw) {
			return nil, &autoPickHardRejectError{
				gate: "evidence_invalid_path",
				msg:  fmt.Sprintf("--evidence-file %d: path traversal segments are not allowed", i+1),
			}
		}
		machine, file, err := splitReplyFile(raw)
		if err != nil {
			return nil, &autoPickHardRejectError{
				gate: "evidence_invalid_path",
				msg:  fmt.Sprintf("--evidence-file %d: %v", i+1, err),
			}
		}
		ext := strings.ToLower(path.Ext(file))
		if err := checkEvidencePathLexical(file, ext); err != nil {
			return nil, &autoPickHardRejectError{
				gate: autoPickHardGate(err),
				msg:  fmt.Sprintf("--evidence-file %d: %v", i+1, err),
			}
		}
		fallback := machine == ""
		switch strings.ToLower(machine) {
		case "":
			machine = origin
		case "hub", "local":
			machine = ""
		default:
			if s.herdr == nil {
				return nil, &autoPickHardRejectError{
					gate: "evidence_invalid_path",
					msg:  fmt.Sprintf("--evidence-file %d: unknown machine", i+1),
				}
			}
			machines := s.herdr.Machines()
			idx := slices.IndexFunc(machines, func(m Machine) bool { return strings.EqualFold(m.ID, machine) })
			if idx < 0 {
				idx = slices.IndexFunc(machines, func(m Machine) bool { return strings.EqualFold(m.Name, machine) })
			}
			if idx < 0 {
				return nil, &autoPickHardRejectError{
					gate: "evidence_invalid_path",
					msg:  fmt.Sprintf("--evidence-file %d: unknown machine", i+1),
				}
			}
			machine = machines[idx].ID
		}
		if machine == "" {
			if err := validateLocalEvidencePath(file, duomuDir); err != nil {
				return nil, &autoPickHardRejectError{
					gate: autoPickHardGate(err),
					msg:  fmt.Sprintf("--evidence-file %d: %v", i+1, err),
				}
			}
		} else {
			if err := checkEvidenceBlockedPrefixes(file, false); err != nil {
				return nil, &autoPickHardRejectError{
					gate: autoPickHardGate(err),
					msg:  fmt.Sprintf("--evidence-file %d: %v", i+1, err),
				}
			}
		}
		files = append(files, replyFile{Name: path.Base(file), Path: file, Machine: machine, Fallback: fallback})
	}
	return files, nil
}
