package session

import "testing"

// The screens are written after what rex format returns for each CLI. Claude
// draws its hint in grey and Codex draws it faint. Both draw typed text in the
// default color.
const (
	rule        = "\x1b[0m\x1b[38;2;138;138;138m────────\x1b[0m\r\n"
	claudeOld   = "\x1b[38;2;0;0;0m❯\u00a0an old message\x1b[0m\r\n"
	claudeEmpty = claudeOld + rule + "\x1b[0m\x1b[38;2;95;95;95m❯\u00a0\x1b[0m\x1b[38;2;95;95;95mTry \"fix lint errors\"\x1b[0m\r\n" +
		rule + "  \x1b[38;5;6m[Model]\x1b[0m\x1b[3;3H\n"
	claudeBare   = rule + "❯\u00a0\r\n" + rule + "\x1b[2;3H\n"
	claudeTyped  = claudeOld + rule + "❯\u00a0half line\r\n" + rule + "\x1b[3;12H\n"
	claudeHome   = rule + "❯\u00a0half line\r\n" + rule + "\x1b[2;3H\n"
	claudeLines  = rule + "❯\u00a0line one\r\n  line two\r\n" + rule + "\x1b[3;11H\n"
	claudeShell  = rule + "\x1b[38;2;217;0;128m!\u00a0\x1b[0mls\r\n" + rule + "\x1b[2;5H\n"
	codexEmpty   = "\x1b[0m\x1b[1m›\x1b[1C\x1b[0m\x1b[2mAsk Codex to do anything\x1b[0m\r\n\r\n  status\x1b[1;3H\n"
	codexTyped   = "\x1b[0m\x1b[1m›\x1b[1C\x1b[0mhalf line\r\n\r\n  status\x1b[1;12H\n"
	codexLines   = "\x1b[0m\x1b[1m›\x1b[1C\x1b[0m\r\n  b\r\n\r\n  status\x1b[1;3H\n"
	codexDialog  = "  Allow the command?\r\n\x1b[1m› 1. Yes\x1b[0m\r\n  2. No\r\n\x1b[4;1H\n"
	noCursorInfo = rule + "❯\u00a0\r\n" + rule
)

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
		"claude shell mode":          {claudeShell, false},
		"codex hint":                 {codexEmpty, true},
		"codex typed":                {codexTyped, false},
		"codex empty first line":     {codexLines, false},
		"codex dialog":               {codexDialog, false},
		"no cursor":                  {noCursorInfo, false},
		"cursor below the screen":    {rule + "❯\u00a0\r\n\x1b[9;3H\n", false},
	}
	for name, tc := range cases {
		if got := inputEmpty(tc.screen); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
