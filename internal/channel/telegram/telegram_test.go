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
	if got := fmt.Sprint(first.params); got != "map[allowed_updates:[message callback_query] offset:0 timeout:50]" {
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

// signed returns the callback data of a button that Send makes for text.
func signed(text string) string {
	return New(Config{Token: testToken}).mac(text) + text
}

func TestReceiveTaps(t *testing.T) {
	c, calls := fakeAPI(t, fmt.Sprintf(`{"ok":true,"result":[
		{"update_id":20,"callback_query":{"id":"q1","from":{"id":999},"message":{"chat":{"id":999}},"data":%[1]q}},
		{"update_id":21,"callback_query":{"id":"q2","from":{"id":42},"message":{"chat":{"id":-100}},"data":%[1]q}},
		{"update_id":22,"callback_query":{"id":"q3","from":{"id":42},"message":{"chat":{"id":42}},"data":%[1]q}},
		{"update_id":23,"callback_query":{"id":"q4","from":{"id":42},"message":{"chat":{"id":42}},"data":"stop aaaaaa"}}
	]}`, signed("read aaaaaa")), `{"ok":true,"result":true}`, `{"ok":true,"result":true}`, `{"ok":true,"result":[]}`)

	got, err := c.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The tap on a button the client sent comes back as the command it
	// stands for. A tap on a button with no valid MAC, which a text can make
	// with <tg-button>, is dropped.
	if want := []channel.Message{{Text: "read aaaaaa"}}; !slices.Equal(got, want) {
		t.Errorf("messages = %+v, want %+v", got, want)
	}

	// Only the taps of the allowed user in his own chat get an answer.
	var paths []string
	for _, call := range *calls {
		paths = append(paths, strings.TrimPrefix(call.path, "/bot"+testToken+"/"))
	}
	if want := []string{"getUpdates", "answerCallbackQuery", "answerCallbackQuery", "getUpdates"}; !slices.Equal(paths, want) {
		t.Fatalf("calls = %v, want %v", paths, want)
	}
	if q3, q4 := (*calls)[1].params["callback_query_id"], (*calls)[2].params["callback_query_id"]; q3 != "q3" || q4 != "q4" {
		t.Errorf("answered the taps %v and %v, want q3 and q4", q3, q4)
	}
}

// buttons is how the two actions of the Send tests look in a request.
var buttons = fmt.Sprintf("map[inline_keyboard:[[map[callback_data:%s text:aaaaaa done]] [map[callback_data:%s text:Refresh]]]]",
	signed("read aaaaaa"), signed("ls"))

var actions = []channel.Action{{Label: "aaaaaa done", Text: "read aaaaaa"}, {Label: "Refresh", Text: "ls"}}

func TestSendPutsTheButtonsUnderTheLastPart(t *testing.T) {
	c, calls := fakeAPI(t,
		`{"ok":true,"result":{"message_id":100}}`,
		`{"ok":true,"result":{"message_id":101}}`)
	text := strings.Repeat("line\n", 7000)

	ids, err := c.Send(ctx, text, actions...)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"100", "101"}; !slices.Equal(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}

	var joined strings.Builder
	for i, call := range *calls {
		if want := "/bot" + testToken + "/sendRichMessage"; call.path != want {
			t.Errorf("path = %q, want %q", call.path, want)
		}
		rich, _ := call.params["rich_message"].(map[string]any)
		part, _ := rich["markdown"].(string)
		if len(part) > 32768 || !strings.HasSuffix(part, "\n") {
			t.Errorf("part %d has %d bytes and ends with %q, want a cut at a line break", i, len(part), part[len(part)-1:])
		}
		if len(rich) != 2 || rich["skip_entity_detection"] != true || call.params["chat_id"] != float64(testUser) {
			t.Errorf("part %d has the wrong params: %v", i, slices.Sorted(maps.Keys(call.params)))
		}
		joined.WriteString(part)
	}
	if joined.String() != text {
		t.Errorf("the parts do not add up to the text, %d bytes of %d", joined.Len(), len(text))
	}
	if first, last := (*calls)[0].params["reply_markup"], fmt.Sprint((*calls)[1].params["reply_markup"]); first != nil || last != buttons {
		t.Errorf("buttons = %v and %v, want none and %v", first, last, buttons)
	}
}

func TestLinkURLs(t *testing.T) {
	tests := []struct{ text, want string }{
		{"see https://a.io/x_y.", "see [https://a.io/x_y](https://a.io/x_y)."},
		{"http://a.io and /tmp/b", "[http://a.io](http://a.io) and /tmp/b"},
		{"`https://a.io` in code", "`https://a.io` in code"},
		{"```\ncurl https://a.io\n```", "```\ncurl https://a.io\n```"},
		{"[docs](https://a.io)", "[docs](https://a.io)"},
		{"[https://a.io](https://a.io)", "[https://a.io](https://a.io)"},
		{"<https://a.io>", "<https://a.io>"},
		{"(see https://a.io)", "(see [https://a.io](https://a.io))"},
	}
	for _, tt := range tests {
		if got := linkURLs(tt.text); got != tt.want {
			t.Errorf("linkURLs(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestSplit(t *testing.T) {
	tests := []struct {
		text string
		want []string
	}{
		{"", nil},
		{"abcd", []string{"abcd"}},
		{"ab\ncd\nef", []string{"ab\n", "cd\n", "ef"}},
		// A part with no line break is cut between two runes.
		{"aéééb", []string{"aé", "éé", "b"}},
	}
	for _, tt := range tests {
		if got := split(tt.text, 4); !slices.Equal(got, tt.want) {
			t.Errorf("split(%q, 4) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestSendFallsBackToAPlainMessage(t *testing.T) {
	c, calls := fakeAPI(t,
		`{"ok":false,"error_code":400,"description":"Bad Request: any reason"}`,
		`{"ok":true,"result":{"message_id":7}}`)

	ids, err := c.Send(ctx, "| a | b |", actions...)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"7"}; !slices.Equal(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}
	plain := (*calls)[1]
	if want := "/bot" + testToken + "/sendMessage"; plain.path != want {
		t.Errorf("path = %q, want %q", plain.path, want)
	}
	if plain.params["text"] != "| a | b |" || fmt.Sprint(plain.params["reply_markup"]) != buttons {
		t.Errorf("plain message = %v, want the same text and buttons", plain.params)
	}
}

func TestAPIErrorShowsTheDescription(t *testing.T) {
	c, _ := fakeAPI(t,
		`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`,
		`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)

	_, err := c.Send(ctx, "hello")

	want := "telegram sendRichMessage: Bad Request: chat not found\ntelegram sendMessage: Bad Request: chat not found"
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestSendRefusesALongAction(t *testing.T) {
	c, calls := fakeAPI(t)
	long := channel.Action{Label: "Fix", Text: strings.Repeat("x", 57)}

	ids, err := c.Send(ctx, "hello", channel.Action{Label: "Read", Text: "read aaaaaa"}, long)

	if err == nil || !strings.Contains(err.Error(), "the limit is 56") || ids != nil || len(*calls) != 0 {
		t.Errorf("ids %v, error %v, calls %d, want an error that names the limit and no call", ids, err, len(*calls))
	}
}

func TestSetMenu(t *testing.T) {
	c, calls := fakeAPI(t, `{"ok":true,"result":true}`)

	if err := c.SetMenu(ctx, channel.Action{Label: "List the sessions", Text: "ls"}); err != nil {
		t.Fatal(err)
	}
	got := (*calls)[0]
	if want := "/bot" + testToken + "/setMyCommands"; got.path != want {
		t.Errorf("path = %q, want %q", got.path, want)
	}
	if got := fmt.Sprint(got.params); got != "map[commands:[map[command:ls description:List the sessions]]]" {
		t.Errorf("params = %s", got)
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
		// A network error gets no second try as plain text.
		if text := err.Error(); !strings.HasPrefix(text, "telegram sendRichMessage: ") || strings.Contains(text, "sendMessage") || strings.Contains(text, "test-token") {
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
