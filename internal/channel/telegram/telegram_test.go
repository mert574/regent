package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mert574/regent/internal/channel"
)

const (
	testToken = "123456:test-token"
	testUser  = 42
)

var ctx = context.Background()

// call is one request the fake Bot API got.
type call struct {
	path   string
	params map[string]any
}

// fakeAPI starts a server that answers every call with the next reply and
// returns a client for it. The calls it got are behind the pointer.
func fakeAPI(t *testing.T, replies ...string) (*Client, *[]call) {
	t.Helper()
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var params map[string]any
		if err := json.Unmarshal(body, &params); err != nil {
			t.Errorf("request body %q: %v", body, err)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		if len(calls) >= len(replies) {
			t.Errorf("call %d to %s has no reply", len(calls)+1, r.URL.Path)
			return
		}
		reply := replies[len(calls)]
		calls = append(calls, call{r.URL.Path, params})
		if strings.HasPrefix(reply, `{"ok":false`) {
			w.WriteHeader(http.StatusBadRequest)
		}
		io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Token: testToken, AllowedUserID: testUser})
	c.baseURL = srv.URL
	return c, &calls
}

func TestReceiveKeepsOnlyTheAllowedUser(t *testing.T) {
	c, calls := fakeAPI(t, `{"ok":true,"result":[
		{"update_id":8,"message":{"from":{"id":42},"chat":{"id":-100},"text":"ls"}},
		{"update_id":9,"message":{"from":{"id":42},"chat":{"id":42},"text":"run the tests",
			"reply_to_message":{"message_id":41}}},
		{"update_id":10,"message":{"from":{"id":42},"chat":{"id":42},"photo":[]}},
		{"update_id":11,"message":{"from":{"id":999},"chat":{"id":999},"text":"ls"}}
	]}`, `{"ok":true,"result":[]}`)

	got, err := c.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The photo of the allowed user comes through with no text.
	if want := []channel.Message{{ReplyTo: "41", Text: "run the tests"}, {}}; !slices.Equal(got, want) {
		t.Errorf("messages = %+v, want %+v", got, want)
	}

	first, second := (*calls)[0], (*calls)[1]
	if want := "/bot" + testToken + "/getUpdates"; first.path != want {
		t.Errorf("path = %q, want %q", first.path, want)
	}
	if got := fmt.Sprint(first.params); got != "map[allowed_updates:[message] offset:0 timeout:50]" {
		t.Errorf("first call = %s", got)
	}
	// The last update is from another user. The offset moves past it too.
	if got := second.params["offset"]; got != float64(12) {
		t.Errorf("second offset = %v, want 12", got)
	}
}

func TestReceiveConfirmsABatchBeforeItReturns(t *testing.T) {
	c, calls := fakeAPI(t,
		`{"ok":true,"result":[{"update_id":7,"message":{"from":{"id":42},"chat":{"id":42},"text":"one"}}]}`,
		`{"ok":true,"result":[{"update_id":8,"message":{"from":{"id":42},"chat":{"id":42},"text":"two"}}]}`,
		`{"ok":false,"description":"Too Many Requests"}`)

	got, err := c.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []channel.Message{{Text: "one"}, {Text: "two"}}; !slices.Equal(got, want) {
		t.Errorf("messages = %+v, want %+v", got, want)
	}

	// Telegram forgets an update when a later call asks for a higher offset.
	var asked []string
	for _, call := range *calls {
		asked = append(asked, fmt.Sprintf("offset %v timeout %v", call.params["offset"], call.params["timeout"]))
	}
	if want := []string{"offset 0 timeout 50", "offset 8 timeout 0", "offset 9 timeout 0"}; !slices.Equal(asked, want) {
		t.Errorf("calls = %q, want %q", asked, want)
	}
}

func TestSendSplitsALongText(t *testing.T) {
	c, calls := fakeAPI(t,
		`{"ok":true,"result":{"message_id":100}}`,
		`{"ok":true,"result":{"message_id":101}}`,
		`{"ok":true,"result":{"message_id":102}}`)
	// The x moves every é one byte, so byte 4096 is in the middle of a rune.
	text := "x" + strings.Repeat("é", 5000)

	ids, err := c.Send(ctx, text)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"100", "101", "102"}; !slices.Equal(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}

	var joined strings.Builder
	for i, call := range *calls {
		if want := "/bot" + testToken + "/sendMessage"; call.path != want {
			t.Errorf("path = %q, want %q", call.path, want)
		}
		part, _ := call.params["text"].(string)
		if len(part) > 4096 || !utf8.ValidString(part) {
			t.Errorf("part %d has %d bytes, valid = %v", i, len(part), utf8.ValidString(part))
		}
		if len(call.params) != 2 || call.params["chat_id"] != float64(testUser) {
			t.Errorf("part %d has the wrong params: %v", i, slices.Sorted(maps.Keys(call.params)))
		}
		joined.WriteString(part)
	}
	if joined.String() != text {
		t.Errorf("the parts do not add up to the text, %d bytes of %d", joined.Len(), len(text))
	}
}

func TestAPIErrorShowsTheDescription(t *testing.T) {
	c, _ := fakeAPI(t, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)

	_, err := c.Send(ctx, "hello")

	if err == nil || err.Error() != "telegram sendMessage: Bad Request: chat not found" {
		t.Errorf("error = %v", err)
	}
}

func TestErrorsNeverHaveTheToken(t *testing.T) {
	srv := httptest.NewServer(nil)
	srv.Close()
	// One error comes from sending the request and one from building it.
	for name, baseURL := range map[string]string{"server is down": srv.URL, "URL does not parse": "http://bad host"} {
		c := New(Config{Token: testToken, AllowedUserID: testUser})
		c.baseURL = baseURL
		_, err := c.Send(ctx, "hello")
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		if text := err.Error(); !strings.HasPrefix(text, "telegram sendMessage: ") || strings.Contains(text, "test-token") {
			t.Errorf("%s: error %q", name, text)
		}
	}
}

func writeConfig(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "telegram.toml")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfig(t *testing.T) {
	cfg, err := LoadConfig(writeConfig(t, "token = \"123456:test-token\"\nallowed_user_id = 42\n", 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{Token: testToken, AllowedUserID: testUser}); cfg != want {
		t.Errorf("config = %+v, want %+v", cfg, want)
	}
}

func TestExampleFileLoads(t *testing.T) {
	// A checkout gives the file mode 644, so the test loads a copy.
	body, err := os.ReadFile("../../../telegram.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	// The user id in the file is 0, so a copy nobody filled in is refused.
	// That check comes last, so the rest of the file is right.
	_, err = LoadConfig(writeConfig(t, string(body), 0o600))
	if err == nil || !strings.Contains(err.Error(), "allowed_user_id is missing") {
		t.Errorf("error = %v, want only the user id refused", err)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
		mode os.FileMode
		want string
	}{
		{"unknown key", "token = \"123456:test-token\"\nallowed_user_id = 42\nchat = 1", 0o600, "unknown key chat"},
		{"no token", "allowed_user_id = 42", 0o600, "token is missing"},
		{"no user id", `token = "123456:test-token"`, 0o600, "allowed_user_id is missing"},
		{"group can read it", "token = \"123456:test-token\"\nallowed_user_id = 42", 0o640, "chmod 600"},
		{"others can read it", "token = \"123456:test-token\"\nallowed_user_id = 42", 0o604, "chmod 600"},
		{"token has no quotes", "token = 123456:test-token\nallowed_user_id = 42", 0o600, "not valid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadConfig(writeConfig(t, tt.body, tt.mode))
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not have %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "123456") {
				t.Errorf("error %q has a value of the file", err)
			}
		})
	}
}
