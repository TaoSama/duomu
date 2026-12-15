package duomu

import "testing"

func TestDecodeWorkspaceURI(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"percent encoded chinese", "file:///Users/x/%E9%A1%B9%E7%9B%AE", "/Users/x/项目"},
		{"encoded chinese with trailing slash", "file:///Users/x/%E9%A1%B9%E7%9B%AE/", "/Users/x/项目"},
		{"ascii path", "file:///tmp/work", "/tmp/work"},
		{"ascii path trailing slash", "file:///tmp/work/", "/tmp/work"},
		{"space encoded", "file:///tmp/a%20b", "/tmp/a b"},
		{"bare chinese path untouched", "/Users/x/项目", "/Users/x/项目"},
		{"bare ascii path untouched", "/tmp/work", "/tmp/work"},
		{"bare literal percent text untouched", "/tmp/a%20b", "/tmp/a%20b"},
		{"literal percent20 name properly encoded", "file:///tmp/a%2520b", "/tmp/a%20b"},
		{"malformed percent escape falls back", "file:///tmp/%zz", "/tmp/%zz"},
		{"truncated percent escape falls back", "file:///tmp/%E9", "/tmp/%E9"},
		{"invalid utf8 byte falls back", "file:///tmp/%ff%fe", "/tmp/%ff%fe"},
		{"malformed with trailing slash keeps slash stripped", "file:///tmp/%zz/", "/tmp/%zz"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeWorkspaceURI(tc.in); got != tc.want {
				t.Errorf("decodeWorkspaceURI(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestDecodeLsofPath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "chinese utf8 bytes as xHH",
			in:   `/tmp/x/\xe4\xb8\xad\xe6\x96\x87\xe7\x9b\xae\xe5\xbd\x95`,
			want: "/tmp/x/中文目录",
		},
		{
			name: "chinese with ascii prefix",
			in:   `/Users/dev/Workspaces/\xe9\xa1\xb9\xe7\x9b\xae`,
			want: "/Users/dev/Workspaces/项目",
		},
		{
			name: "plain ascii unchanged",
			in:   "/tmp/normal-workspace",
			want: "/tmp/normal-workspace",
		},
		{
			name: "raw utf8 unchanged",
			in:   "/tmp/中文目录",
			want: "/tmp/中文目录",
		},
		{
			name: "raw space unchanged",
			in:   "/tmp/has space",
			want: "/tmp/has space",
		},
		{
			name: "literal backslash is doubled on the wire",
			in:   `/tmp/back\\slash`,
			want: `/tmp/back\slash`,
		},
		{
			name: "literal xHH text stays literal after backslash doubling",
			in:   `literal\\x41name`,
			want: `literal\x41name`,
		},
		{
			name: "c escape newline",
			in:   "a\\nb",
			want: "a\nb",
		},
		{
			name: "c escape tab",
			in:   "a\\tb",
			want: "a\tb",
		},
		{
			name: "c escape carriage return",
			in:   "a\\rb",
			want: "a\rb",
		},
		{
			name: "invalid utf8 bytes fall back to original",
			in:   `/tmp/\xff\xfe`,
			want: `/tmp/\xff\xfe`,
		},
		{
			name: "one invalid byte among valid keeps original",
			in:   `/tmp/a\xe4\xb8\xad\xff`,
			want: `/tmp/a\xe4\xb8\xad\xff`,
		},
		{
			name: "unknown escape falls back",
			in:   `/tmp/\q`,
			want: `/tmp/\q`,
		},
		{
			name: "malformed hex falls back",
			in:   `/tmp/\xZZ`,
			want: `/tmp/\xZZ`,
		},
		{
			name: "truncated hex falls back",
			in:   `/tmp/\x4`,
			want: `/tmp/\x4`,
		},
		{
			name: "trailing lone backslash falls back",
			in:   `/tmp/a\`,
			want: `/tmp/a\`,
		},
		{
			name: "caret control notation left untouched",
			in:   `^Actrl`,
			want: `^Actrl`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeLsofPath(tc.in); got != tc.want {
				t.Errorf("decodeLsofPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
