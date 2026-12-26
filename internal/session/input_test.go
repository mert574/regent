package session

import (
	"fmt"
	"strings"
	"testing"
)

// The screens are written after what rex format returns for each CLI. Claude
// draws its hint in grey and Codex draws it faint. Both draw typed text in the
// default color. Under the box comes a grey rule line or a colored footer.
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
	codexDialog  = "  Allow the command?\r\n\x1b[1m› 1. Yes\x1b[0m\r\n  2. No\r\n\x1b[4;1H\n"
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

func TestInputEmpty(t *testing.T) {
	cases := map[string]struct {
		screen string
		want   bool
	}{
		"claude hint":                {claudeEmpty, true},
		"claude no hint":             {claudeBare, true},
		"claude typed":               {claudeTyped, false},
		"claude cursor at the start": {claudeHome, false},
		"claude two lines":           {claudeLines, false},
		"claude blank lines first":   {claudeBlanks, false},
		"claude shell mode":          {claudeShell, false},
		"codex hint":                 {codexEmpty, true},
		"codex typed":                {codexTyped, false},
		"codex empty first line":     {codexLines, false},
		"codex blank lines first":    {codexBlanks, false},
		"codex dialog":               {codexDialog, false},
		"no cursor":                  {rule + "❯\u00a0\r\n" + rule, false},
		"no line under the box":      {rule + "❯\u00a0\r\n\x1b[2;3H\n", false},
		"cursor below the screen":    {rule + "❯\u00a0\r\n" + rule + "\x1b[9;3H\n", false},
	}
	for name, tc := range cases {
		if got := inputEmpty(tc.screen); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestInputHolds(t *testing.T) {
	long := "[main] " + pasteStart + strings.Repeat("a long report line\n", 90) + pasteEnd
	cases := map[string]struct {
		screen, typed string
		want          bool
	}{
		"one line":           {codexWith("[main] hello"), "[main] hello", true},
		"wrapped line":       {codexWith("[main] a line that wraps over three rows"), "[main] a line that wraps over three rows", true},
		"short paste":        {codexGlyph + "[main] one\r\n  two\r\n\r\n" + footer + "\x1b[2;6H\n", "[main] " + pasteStart + "one\ntwo" + pasteEnd, true},
		"long paste":         {codexWith("[main] [Pasted Content 1710 chars]"), long, true},
		"key after a paste":  {codexWith("[main] [Pasted Content 1710 chars]x"), long, false},
		"key after text":     {codexWith("[main] hellox"), "[main] hello", false},
		"key before text":    {codexWith("x[main] hello"), "[main] hello", false},
		"note without paste": {codexWith("[main] [Pasted Content 5 chars]"), "[main] hello", false},
		"no box":             {codexDialog, "[main] hello", false},
	}
	for name, tc := range cases {
		if got := inputHolds(tc.screen, tc.typed); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
