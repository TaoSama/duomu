package duomu

import "strings"

type shellHeredocSpec struct {
	delim     string
	stripTabs bool
}

// stripShellHeredocs removes here-doc body lines (<<EOF, <<-EOF, <<'EOF',
// <<"EOF", <<\EOF) while preserving the command line containing the operator
// so static statement parsing never treats here-doc text as shell code.
func stripShellHeredocs(src string) string {
	if !strings.Contains(src, "<<") {
		return src
	}
	lines := strings.Split(src, "\n")
	var out strings.Builder
	out.Grow(len(src))
	var pending, queued []shellHeredocSpec
	var inSingle, inDouble bool

	for idx, line := range lines {
		if idx > 0 {
			out.WriteByte('\n')
		}
		if len(pending) > 0 {
			check := strings.TrimSuffix(line, "\r")
			if pending[0].stripTabs {
				check = strings.TrimLeft(check, "\t")
			}
			if check == pending[0].delim {
				pending = pending[1:]
			}
			continue
		}
		out.WriteString(line)
		var linePending []shellHeredocSpec
		inSingle, inDouble, linePending = scanLineHeredocs(line, inSingle, inDouble)
		if len(linePending) > 0 {
			queued = append(queued, linePending...)
		}
		if len(queued) > 0 && !inSingle && !inDouble && !hasTrailingUnescapedBackslash(line) {
			pending = append(pending, queued...)
			queued = queued[:0]
		}
	}
	return out.String()
}

func hasTrailingUnescapedBackslash(line string) bool {
	s := strings.TrimSuffix(line, "\r")
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

func scanLineHeredocs(line string, inSingle, inDouble bool) (bool, bool, []shellHeredocSpec) {
	var specs []shellHeredocSpec
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' && i+1 < len(line) {
				i++
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\\':
			if i+1 < len(line) {
				i++
			}
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '#':
			if i == 0 || strings.IndexByte(" \t;&|()<>", line[i-1]) >= 0 {
				return inSingle, inDouble, specs
			}
		case '<':
			if i+1 >= len(line) || line[i+1] != '<' {
				continue
			}
			if i+2 < len(line) && line[i+2] == '<' {
				i += 2 // here-string <<<
				continue
			}
			j := i + 2
			stripTabs := false
			if j < len(line) && line[j] == '-' {
				stripTabs = true
				j++
			}
			for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
				j++
			}
			delim, next := parseHeredocDelim(line, j)
			if delim != "" {
				specs = append(specs, shellHeredocSpec{delim: delim, stripTabs: stripTabs})
			}
			if next > i {
				i = next - 1
			}
		}
	}
	return inSingle, inDouble, specs
}

func parseHeredocDelim(line string, i int) (string, int) {
	var b strings.Builder
	for i < len(line) {
		c := line[i]
		if strings.IndexByte(" \t\r;&|()<>#", c) >= 0 {
			break
		}
		switch c {
		case '\\':
			if i+1 < len(line) {
				i++
				b.WriteByte(line[i])
			}
		case '\'':
			i++
			for i < len(line) && line[i] != '\'' {
				b.WriteByte(line[i])
				i++
			}
		case '"':
			i++
			for i < len(line) && line[i] != '"' {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				b.WriteByte(line[i])
				i++
			}
		default:
			b.WriteByte(c)
		}
		i++
	}
	return b.String(), i
}
