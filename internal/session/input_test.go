package session

import (
	"fmt"
	"strings"
	"testing"
)

// The screens are written after what rex format returns for each CLI. Claude
// draws its hint in grey and Codex draws it faint. Typed text has the default
// color, except in the Codex theme of bgRow. Under the box comes a grey rule
// line or a colored footer.
const (
	rule        = "\x1b[0m\x1b[38;2;138;138;138m────────\x1b[0m\r\n"
	footer      = "  \x1b[38;2;246;226;183mGPT\x1b[0m · status\r\n"
	claudeOld   = "\x1b[38;2;0;0;0m❯\u00a0an old message\x1b[0m\r\n"
	claudeEmpty = claudeOld + rule + "\x1b[0m\x1b[38;2;95;95;95m❯\u00a0\x1b[0m\x1b[38;2;95;95;95mTry \"fix lint errors\"\x1b[0m\r\n" +
		rule + "  \x1b[38;5;6m[Model]\x1b[0m\x1b[3;3H\n"
	claudeBare   = rule + "❯\u00a0\r\n" + rule + "\x1b[2;3H\n"
	claudeTyped  = claudeOld + rule + "❯\u00a0half line\r\n" + rule + "\x1b[3;12H\n"
	claudeHome   = rule + "❯\u00a0half line\r\n" + rule + "\x1b[2;3H\n"
	claudeLines  = rule + "❯\u00a0line one\r\n  line two\r\n" + rule + "\x1b[3;11H\n"
	claudeBlanks = rule + "❯\u00a0\r\n\r\n\r\n  text\r\n" + rule + "\x1b[2;3H\n"
	claudeShell  = rule + "\x1b[38;2;217;0;128m!\u00a0\x1b[0mls\r\n" + rule + "\x1b[2;5H\n"
	codexGlyph   = "\x1b[0m\x1b[1m›\x1b[1C\x1b[0m"
	codexEmpty   = codexGlyph + "\x1b[2mAsk Codex to do anything\x1b[0m\r\n\r\n" + footer + "\x1b[1;3H\n"
	codexTyped   = codexGlyph + "half line\r\n\r\n" + footer + "\x1b[1;12H\n"
	codexLines   = codexGlyph + "\r\n  b\r\n\r\n" + footer + "\x1b[1;3H\n"
	codexBlanks  = codexGlyph + "\r\n\r\n  foo\r\n\r\n" + footer + "\x1b[1;3H\n"
	codexDialog  = "  Allow the command?\r\n\x1b[1m› 1. Yes\x1b[0m\r\n  2. No\r\n\r\n" + footer + "\x1b[2;3H\n"
	// Claude draws ultrathink in a color for each letter.
	claudeBright = rule + "❯\u00a0\x1b[38;2;235;95;87mu\x1b[38;2;255;185;137ml\x1b[38;2;145;200;130mt\x1b[0m\r\n" + rule + "\x1b[2;3H\n"
)

// codexWith is a Codex screen whose box shows text, wrapped at 20 columns,
// with the cursor at its end.
func codexWith(text string) string {
	var rows []string
	for len(text) > 20 {
		rows, text = append(rows, text[:20]), text[20:]
	}
	rows = append(rows, text)
	return codexGlyph + strings.Join(rows, "\r\n  ") + "\r\n\r\n" + footer + fmt.Sprintf("\x1b[%d;%dH\n", len(rows), len(text)+3)
}

// bgRow is one row of the Codex box in the theme that gives the box a
// background. That theme draws typed text in a color of its own too.
func bgRow(text string) string {
	return "\x1b[0m\x1b[38;2;32;35;40m\x1b[48;2;244;244;244m" + text + "      \x1b[0m\r\n"
}

var (
	bgEmpty  = bgRow("›\x1b[2m Ask Codex to do anything") + bgRow("") + footer + "\x1b[1;3H\n"
	bgTyped  = bgRow("› abc def") + bgRow("") + footer + "\x1b[1;10H\n"
	bgHome   = bgRow("› abc def") + bgRow("") + footer + "\x1b[1;3H\n"
	bgBlanks = bgRow("› ") + bgRow("") + bgRow("  foo") + bgRow("") + footer + "\x1b[1;3H\n"
	bgLong   = bgRow("› [main] a line that") + bgRow("  wraps in the box") + bgRow("") + footer + "\x1b[2;20H\n"
)

func TestInputEmpty(t *testing.T) {
	cases := map[string]struct {
		screen   string
		provider Provider
		want     bool
	}{
		"claude hint":                {claudeEmpty, Claude, true},
		"claude no hint":             {claudeBare, Claude, true},
		"claude typed":               {claudeTyped, Claude, false},
		"claude cursor at the start": {claudeHome, Claude, false},
		"claude two lines":           {claudeLines, Claude, false},
		"claude blank lines first":   {claudeBlanks, Claude, false},
		"claude shell mode":          {claudeShell, Claude, false},
		"claude bright word":         {claudeBright, Claude, false},
		"codex hint":                 {codexEmpty, Codex, true},
		"codex typed":                {codexTyped, Codex, false},
		"codex empty first line":     {codexLines, Codex, false},
		"codex blank lines first":    {codexBlanks, Codex, false},
		"codex dialog":               {codexDialog, Codex, false},
		"background hint":            {bgEmpty, Codex, true},
		"background typed":           {bgTyped, Codex, false},
		"background cursor at start": {bgHome, Codex, false},
		"background blank lines":     {bgBlanks, Codex, false},
		"no cursor":                  {rule + "❯\u00a0\r\n" + rule, Claude, false},
		"no line under the box":      {rule + "❯\u00a0\r\n\x1b[2;3H\n", Claude, false},
		"cursor below the screen":    {rule + "❯\u00a0\r\n" + rule + "\x1b[9;3H\n", Claude, false},
		"cursor under the box":       {rule + "❯\u00a0\r\n" + rule + "\x1b[3;3H\n", Claude, false},
	}
	for name, tc := range cases {
		if got := inputEmpty(tc.screen, tc.provider); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestInputHolds(t *testing.T) {
	long := "[main] " + pasteStart + strings.Repeat("a long report line\n", 90) + pasteEnd
	tall := "[main] " + pasteStart + "item 1\nitem 2\nitem 3\nitem 4" + pasteEnd
	cases := map[string]struct {
		screen, typed string
		want          bool
	}{
		"one line":           {codexWith("[main] hello"), "[main] hello", true},
		"wrapped line":       {codexWith("[main] a line that wraps over three rows"), "[main] a line that wraps over three rows", true},
		"background wrapped": {bgLong, "[main] a line that wraps in the box", true},
		"short paste":        {codexGlyph + "[main] one\r\n  two\r\n\r\n" + footer + "\x1b[2;6H\n", "[main] " + pasteStart + "one\ntwo" + pasteEnd, true},
		"long paste":         {codexWith("[main] [Pasted Content 1710 chars]"), long, true},
		"key after a paste":  {codexWith("[main] [Pasted Content 1710 chars]x"), long, false},
		"other paste":        {codexWith("[main] [Pasted Content 1711 chars]"), long, false},
		"fast line as note":  {codexWith("[Pasted Content 12 chars]"), "[main] hello", true},
		"scrolled box":       {bgRow("› item 3        ↑") + bgRow("  item 4") + bgRow("") + footer + "\x1b[2;9H\n", tall, true},
		"scrolled box, key":  {bgRow("› item 3        ↑") + bgRow("  item 4x") + bgRow("") + footer + "\x1b[2;10H\n", tall, false},
		"key after text":     {codexWith("[main] hellox"), "[main] hello", false},
		"key before text":    {codexWith("x[main] hello"), "[main] hello", false},
		"note without paste": {codexWith("[main] [Pasted Content 5 chars]"), "[main] hello", false},
		"no box":             {codexDialog, "[main] hello", false},
	}
	for name, tc := range cases {
		if got := inputHolds(tc.screen, Codex, tc.typed); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
