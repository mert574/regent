package registry

import (
	"slices"
	"testing"
)

func TestWaitingTexts(t *testing.T) {
	st := openTemp(t)
	mustCreate(t, st, sample("aaaaaa"))
	mustCreate(t, st, sample("bbbbbb"))

	add := func(sessionID, text, marker string) int64 {
		t.Helper()
		id, err := st.AddWaitingText(ctx, sessionID, text, marker)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	markers := func() []string {
		t.Helper()
		texts, err := st.WaitingTexts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, w := range texts {
			out = append(out, w.SessionID+" "+w.Marker+" "+w.Text)
		}
		return out
	}
	answer := add("bbbbbb", "DONE: b", "answer:1")
	add("aaaaaa", "Session aaaaaa is gone.", "gone")
	add("bbbbbb", "Session bbbbbb reported an error.", "error")
	if got, want := markers(), []string{
		"bbbbbb answer:1 DONE: b",
		"aaaaaa gone Session aaaaaa is gone.",
		"bbbbbb error Session bbbbbb reported an error.",
	}; !slices.Equal(got, want) {
		t.Fatalf("WaitingTexts = %q, want %q", got, want)
	}

	if err := st.WaitingTextSent(ctx, answer); err != nil {
		t.Fatal(err)
	}
	if s, err := st.Get(ctx, "bbbbbb"); err != nil || s.Handled != "answer:1" {
		t.Errorf("after WaitingTextSent the handled marker is %q, %v, want answer:1", s.Handled, err)
	}
	if err := st.DropWaitingTexts(ctx, "bbbbbb"); err != nil {
		t.Fatal(err)
	}
	if got, want := markers(), []string{"aaaaaa gone Session aaaaaa is gone."}; !slices.Equal(got, want) {
		t.Errorf("WaitingTexts = %q, want %q", got, want)
	}

	if _, err := st.AddWaitingText(ctx, "ffffff", "text", "gone"); err == nil {
		t.Error("a text of an unknown session gave no error")
	}
}
