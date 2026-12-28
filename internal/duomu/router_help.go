package duomu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// inlinedHelpSections lists the 7 built-in help topics that older releases
// wrote under help/<topic>.md and that now live inline in ROUTER.md.
// Explicitly excludes "memory" (which was never generated as help/memory.md)
// and any user-created custom help files.
var inlinedHelpSections = map[string]string{
	"authorization": "## Authorization and recovery",
	"cli":           "## CLI",
	"ledger":        "### Human-message ledger",
	"replies":       "## Replies",
	"tasks":         "## Task follow-up",
	"topics":        "### Topics",
	"workers":       "## Worker and webhook events",
}

var legacyHelpSections = map[string]string{
	"authorization": "## Authorization and recovery",
	"cli":           "## CLI",
	"external":      "## External conversations",
	"ledger":        "### Human-message ledger",
	"memory":        "## Memory",
	"replies":       "## Replies",
	"topics":        "### Topics",
	"richtext":      "### Rich text",
	"tasks":         "## Task follow-up",
	"timers":        "### Proactivity in chat:main",
	"workers":       "## Worker and webhook events",
}

func validHelpTopic(topic string) bool {
	if topic == "" || topic[0] < 'a' || topic[0] > 'z' {
		return false
	}
	for _, r := range topic[1:] {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// splitRouterHelp keeps marked reference blocks out of the up-front manual.
// Each <!-- help:topic --> ... <!-- /help:topic --> block becomes one help file.
func splitRouterHelp(doc string) (string, map[string]string, error) {
	var main strings.Builder
	topics := map[string]string{}
	topic := ""
	var body strings.Builder
	for _, line := range strings.SplitAfter(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<!-- help:") && strings.HasSuffix(trimmed, " -->") {
			if topic != "" {
				return "", nil, fmt.Errorf("nested Router help block %q", trimmed)
			}
			topic = strings.TrimSuffix(strings.TrimPrefix(trimmed, "<!-- help:"), " -->")
			if !validHelpTopic(topic) {
				return "", nil, fmt.Errorf("invalid Router help topic %q", topic)
			}
			if _, exists := topics[topic]; exists {
				return "", nil, fmt.Errorf("duplicate Router help topic %q", topic)
			}
			body.Reset()
			continue
		}
		if strings.HasPrefix(trimmed, "<!-- /help:") && strings.HasSuffix(trimmed, " -->") {
			closing := strings.TrimSuffix(strings.TrimPrefix(trimmed, "<!-- /help:"), " -->")
			if closing != topic {
				return "", nil, fmt.Errorf("unexpected Router help close %q", closing)
			}
			topics[topic] = strings.TrimSpace(body.String()) + "\n"
			topic = ""
			continue
		}
		if topic == "" {
			main.WriteString(line)
		} else {
			body.WriteString(line)
		}
	}
	if topic != "" {
		return "", nil, fmt.Errorf("unclosed Router help topic %q", topic)
	}
	return main.String(), topics, nil
}

func writeRouterHelpFiles(dir string, topics map[string]string, render func(string) string) error {
	helpDir := filepath.Join(dir, "help")
	for topic := range inlinedHelpSections {
		if _, ok := topics[topic]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(helpDir, topic+".md")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(topics) == 0 {
		return nil
	}
	if err := os.MkdirAll(helpDir, 0o700); err != nil {
		return err
	}
	for topic, body := range topics {
		body = strings.TrimSpace(render(body))
		if body != "" {
			body += "\n"
		}
		if err := os.WriteFile(filepath.Join(helpDir, topic+".md"), []byte(body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func markdownSection(doc, heading string) (string, bool) {
	lines := strings.SplitAfter(doc, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != heading {
			continue
		}
		level := len(heading) - len(strings.TrimLeft(heading, "#"))
		var body strings.Builder
		body.WriteString(line)
		fence := ""
		for _, next := range lines[i+1:] {
			trimmed := strings.TrimSpace(next)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				marker := trimmed[:3]
				if fence == "" {
					fence = marker
				} else if fence == marker {
					fence = ""
				}
				body.WriteString(next)
				continue
			}
			if fence == "" && strings.HasPrefix(trimmed, "#") {
				nextLevel := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
				if nextLevel <= level && len(trimmed) > nextLevel && trimmed[nextLevel] == ' ' {
					return body.String(), true
				}
			}
			body.WriteString(next)
		}
		return body.String(), true
	}
	return "", false
}

func helpTopics(dir string) ([]string, error) {
	set := map[string]bool{}
	for topic := range legacyHelpSections {
		set[topic] = true
	}
	files, err := os.ReadDir(filepath.Join(dir, "help"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, file := range files {
		if !file.IsDir() && strings.HasSuffix(file.Name(), ".md") {
			set[strings.TrimSuffix(file.Name(), ".md")] = true
		}
	}
	topics := make([]string, 0, len(set))
	for topic := range set {
		topics = append(topics, topic)
	}
	sort.Strings(topics)
	return topics, nil
}

func readRouterHelp(dir, topic string) (string, error) {
	if !validHelpTopic(topic) {
		return "", fmt.Errorf("invalid help topic %q", topic)
	}
	if heading := inlinedHelpSections[topic]; heading != "" {
		manual, err := os.ReadFile(filepath.Join(dir, "ROUTER.md"))
		if err == nil {
			if body, ok := markdownSection(string(manual), heading); ok {
				return body, nil
			}
		} else if !os.IsNotExist(err) {
			return "", err
		}
		raw, herr := os.ReadFile(filepath.Join(dir, "help", topic+".md"))
		if herr == nil {
			return string(raw), nil
		}
		if !os.IsNotExist(herr) {
			return "", herr
		}
		if os.IsNotExist(err) {
			return "", errRouterDirNotFound
		}
		topics, terr := helpTopics(dir)
		if terr != nil {
			return "", terr
		}
		return "", fmt.Errorf("unknown help topic %q; available: %s", topic, strings.Join(topics, ", "))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "help", topic+".md"))
	if err == nil {
		return string(raw), nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	manual, err := os.ReadFile(filepath.Join(dir, "ROUTER.md"))
	if os.IsNotExist(err) {
		return "", errRouterDirNotFound
	}
	if err != nil {
		return "", err
	}
	if heading := legacyHelpSections[topic]; heading != "" {
		if body, ok := markdownSection(string(manual), heading); ok {
			return body, nil
		}
	}
	topics, err := helpTopics(dir)
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("unknown help topic %q; available: %s", topic, strings.Join(topics, ", "))
}
