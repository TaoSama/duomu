package duomu

import "testing"

func TestMarkScreenCursor(t *testing.T) {
	cases := []struct {
		name, text, want string
		rows             int
		found            bool
		kind             string // the pane's agent; claude unless shell
		shell            bool
	}{
		{
			// Claude Code's input row as herdr 0.9.5 reads it: the caret is
			// an inverse cell, which gives up its inverse to the real cursor.
			name: "claude painted caret",
			text: "● done\r\n\x1b[0m\x1b[38;2;153;153;153m❯\u00a0\x1b[0m\x1b[7m \x1b[0m\r\n  \x1b[38;5;8m⏵⏵ bypass\x1b[0m",
			want: "● done\r\n\x1b[0m\x1b[38;2;153;153;153m❯\u00a0\x1b[0m\x1b[7m\x1b7\x1b[27m \x1b[7m\x1b[0m\r\n  \x1b[38;5;8m⏵⏵ bypass\x1b[0m",
			rows: 40, found: true,
		},
		{
			name:  "caret inside typed text keeps the rest of the row as it was",
			text:  "❯ hel\x1b[7ml\x1b[0mo",
			want:  "❯ hel\x1b[7m\x1b7\x1b[27ml\x1b[7m\x1b[0mo",
			found: true,
		},
		{
			name:  "a colour index 7 isn't inverse, nor is a reversed status bar",
			text:  "\x1b[38;5;7m❯ hi\x1b[0m\r\n\x1b[7m NORMAL \x1b[0m",
			want:  "\x1b[38;5;7m❯ hi\x1b7\x1b[0m\r\n\x1b[7m NORMAL \x1b[0m",
			found: true,
		},
		{
			name:  "codex composer placeholder: the cursor is before it",
			text:  "› \x1b[2mAsk Codex to do anything\x1b[0m\r\n\r\n  ? for shortcuts",
			want:  "› \x1b[2m\x1b7Ask Codex to do anything\x1b[0m\r\n\r\n  ? for shortcuts",
			found: true,
		},
		{
			name:  "codex truecolor gray placeholder: cursor before placeholder",
			text:  "› \x1b[38;2;153;153;153mAsk Codex to do anything\x1b[0m\r\n\r\n  ? for shortcuts",
			want:  "› \x1b[38;2;153;153;153m\x1b7Ask Codex to do anything\x1b[0m\r\n\r\n  ? for shortcuts",
			kind:  "codex",
			found: true,
		},
		{
			name:  "agy truecolor gray placeholder: cursor before placeholder",
			text:  "│ > \x1b[38;2;95;95;95mAsk anything\x1b[0m │",
			want:  "│ > \x1b[38;2;95;95;95m\x1b7Ask anything\x1b[0m │",
			kind:  "agy",
			found: true,
		},
		{
			name:  "claude truecolor gray suggestion without painted caret: cursor before suggestion",
			text:  "\x1b[0m\x1b[38;2;138;138;138m──────────\x1b[0m\r\n❯\u00a0\x1b[0m\x1b[38;2;95;95;95mrun tests\x1b[0m\r\n\x1b[0m\x1b[38;2;138;138;138m──────────\x1b[0m",
			want:  "\x1b[0m\x1b[38;2;138;138;138m──────────\x1b[0m\r\n❯\u00a0\x1b[0m\x1b[38;2;95;95;95m\x1b7run tests\x1b[0m\r\n\x1b[0m\x1b[38;2;138;138;138m──────────\x1b[0m",
			found: true,
		},
		{
			name:  "claude colon truecolor gray suggestion: cursor before suggestion",
			text:  "❯\u00a0\x1b[38:2::153:153:153mrun tests\x1b[0m",
			want:  "❯\u00a0\x1b[38:2::153:153:153m\x1b7run tests\x1b[0m",
			found: true,
		},
		{
			name:  "256-color gray ramp suggestion: cursor before suggestion",
			text:  "❯ \x1b[38;5;245mrun tests\x1b[0m",
			want:  "❯ \x1b[38;5;245m\x1b7run tests\x1b[0m",
			found: true,
		},
		{
			name:  "truecolor white text is typed, not a suggestion",
			text:  "❯ \x1b[38;2;255;255;255mrun tests\x1b[0m",
			want:  "❯ \x1b[38;2;255;255;255mrun tests\x1b7\x1b[0m",
			found: true,
		},
		{
			name:  "gray reset mid-row with typed tail: cursor at end",
			text:  "❯ \x1b[38;2;95;95;95mrun\x1b[39m tests",
			want:  "❯ \x1b[38;2;95;95;95mrun\x1b[39m tests\x1b7",
			found: true,
		},
		{
			name:  "empty boxed prompt with gray borders: cursor after prompt, not before border",
			text:  "\x1b[38;2;136;136;136m│\x1b[0m >        \x1b[38;2;136;136;136m│\x1b[0m",
			want:  "\x1b[38;2;136;136;136m│\x1b[0m > \x1b7       \x1b[38;2;136;136;136m│\x1b[0m",
			found: true,
		},
		{
			name:  "boxed prompt: after the text, not the border",
			text:  "╭────╮\r\n│ > fix it   │\r\n╰────╯",
			want:  "╭────╮\r\n│ > fix it\x1b7   │\r\n╰────╯",
			found: true,
		},
		{
			name:  "empty boxed prompt: one space after the mark",
			text:  "│ >                  │\r\n╰──╯",
			want:  "│ > \x1b7                 │\r\n╰──╯",
			found: true,
		},
		{
			name:  "empty prompt: after the space",
			text:  "› \r\n  status line",
			want:  "› \x1b7\r\n  status line",
			found: true,
		},
		{
			name:  "a menu's selected choice is not a prompt",
			text:  "\x1b[1m$ ls\x1b[0m\r\n❯ 1. Yes\r\n  2. No",
			want:  "\x1b[1m$ ls\x1b[0m\r\n❯ 1. Yes\r\n  2. No\x1b7",
			found: true,
		},
		{
			name: "shell prompt whose trailing space was dropped", shell: true,
			text:  "out\r\nme@mac ~ %\r\n   \r\n",
			want:  "out\r\nme@mac ~ % \x1b7\r\n   \r\n",
			found: true,
		},
		{
			name: "shell mid-command", shell: true,
			text:  "me@mac ~ % ls -la",
			want:  "me@mac ~ % ls -la\x1b7",
			found: true,
		},
		{
			name: "only the visible rows count",
			text: "\x1b[7mx\x1b[0m\r\nb\r\nc",
			want: "\x1b[7mx\x1b[0m\r\nb\r\nc\x1b7",
			rows: 2, found: true,
		},
		{
			name:  "OSC hyperlinks print nothing",
			text:  "\x1b]8;;https://x\x07link\x1b]8;;\x1b\\ \x1b[7mz\x1b[0m",
			want:  "\x1b]8;;https://x\x07link\x1b]8;;\x1b\\ \x1b[7m\x1b7\x1b[27mz\x1b[7m\x1b[0m",
			found: true,
		},
		{
			// Codex draws no caret: a lone inverse cell is its own, and stays.
			name:  "codex keeps its inverse cells",
			text:  "\x1b[7m1\x1b[0m next\r\n› hi",
			want:  "\x1b[7m1\x1b[0m next\r\n› hi\x1b7",
			kind:  "codex",
			found: true,
		},
		{
			// An agent's picture gains nothing but the mark.
			name:  "an agent's row ending in a prompt sign gets no space",
			text:  "out\r\nwaiting >",
			want:  "out\r\nwaiting >\x1b7",
			kind:  "agy",
			found: true,
		},
		{name: "empty", text: "", want: ""},
		{name: "blank screen", text: "\x1b[0m  \r\n", want: "\x1b[0m  \r\n"},
	}
	for _, c := range cases {
		kind := c.kind
		if kind == "" && !c.shell {
			kind = "claude"
		}
		got, found := markScreenCursor(c.text, c.rows, kind)
		if got != c.want || found != c.found {
			t.Errorf("%s:\n got %q %v\nwant %q %v", c.name, got, found, c.want, c.found)
		}
	}
}

func TestApplySGRGray(t *testing.T) {
	cases := []struct {
		name                       string
		params                     string
		initInv, initDim, initGray bool
		wantInv, wantDim, wantGray bool
	}{
		{name: "truecolor light theme gray", params: "38;2;95;95;95", wantGray: true},
		{name: "truecolor dark theme gray", params: "38;2;153;153;153", wantGray: true},
		{name: "truecolor gray low bound", params: "38;2;64;64;64", wantGray: true},
		{name: "truecolor gray high bound", params: "38;2;192;192;192", wantGray: true},
		{name: "truecolor below gray bound", params: "38;2;63;63;63", wantGray: false},
		{name: "truecolor above gray bound", params: "38;2;193;193;193", wantGray: false},
		{name: "truecolor black", params: "38;2;0;0;0", wantGray: false},
		{name: "truecolor white", params: "38;2;255;255;255", wantGray: false},
		{name: "truecolor hue", params: "38;2;95;95;120", wantGray: false},
		{name: "truecolor truncated", params: "38;2;95;95", initGray: true, wantGray: false},
		{name: "colon truecolor with empty colorspace", params: "38:2::95:95:95", wantGray: true},
		{name: "colon truecolor with numeric colorspace", params: "38:2:0:153:153:153", wantGray: true},
		{name: "colon truecolor without colorspace", params: "38:2:95:95:95", wantGray: true},
		{name: "colon truecolor non-gray clears prior gray", params: "38:2::255:255:255", initGray: true, wantGray: false},
		{name: "colon background gray does not set fg gray", params: "48:2::95:95:95", wantGray: false},
		{name: "colon underline gray does not clear fg gray", params: "58:2::95:95:95", initGray: true, wantGray: true},
		{name: "256-color bright black index 8", params: "38;5;8", wantGray: true},
		{name: "256-color standard white index 7", params: "38;5;7", wantGray: false},
		{name: "256-color system blue index 4", params: "38;5;4", wantGray: false},
		{name: "256-color cube gray 59", params: "38;5;59", wantGray: true},
		{name: "256-color cube gray 102", params: "38;5;102", wantGray: true},
		{name: "256-color cube gray 145", params: "38;5;145", wantGray: true},
		{name: "256-color cube black 16", params: "38;5;16", wantGray: false},
		{name: "256-color cube light gray 188", params: "38;5;188", wantGray: false},
		{name: "256-color cube white 231", params: "38;5;231", wantGray: false},
		{name: "256-color ramp too dark 237", params: "38;5;237", wantGray: false},
		{name: "256-color ramp low bound 238", params: "38;5;238", wantGray: true},
		{name: "256-color ramp mid 245", params: "38;5;245", wantGray: true},
		{name: "256-color ramp high bound 250", params: "38;5;250", wantGray: true},
		{name: "256-color ramp too light 251", params: "38;5;251", wantGray: false},
		{name: "256-color out of range 256", params: "38;5;256", initGray: true, wantGray: false},
		{name: "colon 256-color ramp 245", params: "38:5:245", wantGray: true},
		{name: "bright black 90", params: "90", wantGray: true},
		{name: "default fg 39 clears gray keeps dim", params: "39", initDim: true, initGray: true, wantDim: true, wantGray: false},
		{name: "reset 0 clears all", params: "0", initInv: true, initDim: true, initGray: true},
		{name: "compound reset then truecolor gray", params: "0;38;2;95;95;95", initInv: true, initDim: true, wantGray: true},
		{name: "truecolor gray then non-gray resets", params: "38;2;95;95;95;38;2;20;20;20", wantGray: false},
		{name: "truecolor bg does not alter fg gray", params: "38;2;95;95;95;48;2;2;7;0", wantGray: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv, dim, gray := applySGR(tc.params, tc.initInv, tc.initDim, tc.initGray)
			if inv != tc.wantInv || dim != tc.wantDim || gray != tc.wantGray {
				t.Fatalf("applySGR(%q) = (inv=%v, dim=%v, gray=%v), want (inv=%v, dim=%v, gray=%v)",
					tc.params, inv, dim, gray, tc.wantInv, tc.wantDim, tc.wantGray)
			}
		})
	}
}
