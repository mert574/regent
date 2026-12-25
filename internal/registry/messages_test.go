package registry

import (
	"errors"
	"testing"
)

func TestLinkMessage(t *testing.T) {
	st := openTemp(t)
	mustCreate(t, st, sample("aaaaaa"))
	mustCreate(t, st, sample("bbbbbb"))

	link := func(messageID, sessionID string) {
		t.Helper()
		if err := st.LinkMessage(ctx, "telegram", messageID, sessionID); err != nil {
			t.Fatal(err)
		}
	}
	link("100", "aaaaaa")
	link("102", "bbbbbb")

	for messageID, want := range map[string]string{"100": "aaaaaa", "102": "bbbbbb"} {
		if got, err := st.MessageSession(ctx, "telegram", messageID); err != nil || got != want {
			t.Errorf("MessageSession(%s) = %q, %v, want %q", messageID, got, err, want)
		}
	}
	if _, err := st.MessageSession(ctx, "telegram", "103"); !errors.Is(err, ErrNotLinked) {
		t.Errorf("unknown message: err = %v, want ErrNotLinked", err)
	}
	if _, err := st.MessageSession(ctx, "signal", "100"); !errors.Is(err, ErrNotLinked) {
		t.Errorf("other channel: err = %v, want ErrNotLinked", err)
	}

	link("100", "bbbbbb")
	if got, err := st.MessageSession(ctx, "telegram", "100"); err != nil || got != "bbbbbb" {
		t.Errorf("after a second link: %q, %v, want bbbbbb", got, err)
	}

	if err := st.LinkMessage(ctx, "telegram", "104", "ffffff"); err == nil {
		t.Error("a link to an unknown session gave no error")
	}
}
