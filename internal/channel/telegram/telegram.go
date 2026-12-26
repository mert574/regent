// Package telegram implements channel.Channel with a Telegram bot that talks
// to one user.
//
// The token of the bot and the id of the user are in a TOML file that only
// its owner can read:
//
//	token           = "123456789:replace-with-the-token-of-your-bot"
//	allowed_user_id = 0 # your own Telegram user id
//
// LoadConfig reads the file and New returns the client:
//
//	cfg, err := telegram.LoadConfig(path)
//	if err != nil {
//		return err
//	}
//	ch := telegram.New(cfg)
//
// The bot talks to that user only, in the private chat the user has with
// it. A message or a tap on a button from another account or from another
// chat is dropped with no answer. A tap on a button that this package did
// not send is dropped too, because a rich text can make its own buttons.
//
// Send posts each text as a rich message, which shows Markdown tables, code
// blocks and headings. Each action becomes an inline button under the
// message. SetMenu sets the list of commands that Telegram shows next to the
// text field.
//
// The token is part of the URL of every request. No error of this package
// has the token or the URL in its text.
package telegram

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/mert574/regent/internal/channel"
)

const (
	// maxRichBytes is the size of the largest rich message Send makes.
	// Telegram allows 32768 characters.
	maxRichBytes = 32768
	// maxPlainBytes is the size of the largest plain message Send makes.
	// Telegram allows 4096 UTF-16 units and a text never has more units than
	// bytes.
	maxPlainBytes = 4096
	// macLen is the length of the MAC in front of the data of a button.
	macLen = 8
	// maxActionBytes is the size of the largest Text of an action. Telegram
	// allows 64 bytes of callback data, and the MAC takes macLen of them.
	maxActionBytes = 64 - macLen
	// pollSeconds is how long Telegram holds a getUpdates call open when
	// there is no message.
	pollSeconds = 50
	// httpTimeout is the limit for one request. It is longer than the poll,
	// so a poll with no message ends by itself.
	httpTimeout = (pollSeconds + 15) * time.Second
)

// Config holds the settings of the bot.
type Config struct {
	// Token is the token BotFather gave the bot.
	Token string `toml:"token"`
	// AllowedUserID is the Telegram id of the only user the bot talks to.
	AllowedUserID int64 `toml:"allowed_user_id"`
	// APIURL is the address of the Bot API server, like
	// "http://localhost:8081" for a server you run yourself. New uses
	// https://api.telegram.org when it is empty.
	APIURL string `toml:"api_url"`
}

// LoadConfig reads and checks the Telegram config file at path.
//
// It returns an error when group or others can read the file, when the file
// has a key it does not know, when the token is empty and when the user id is
// zero. The errors name the file and never quote a value from it.
func LoadConfig(path string) (Config, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Config{}, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return Config{}, fmt.Errorf("%s: other users can read the file, run chmod 600 on it", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		// The text of a TOML error can quote a piece of the value.
		return Config{}, fmt.Errorf("%s: the file is not valid, compare it with telegram.example.toml", path)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return Config{}, fmt.Errorf("%s: unknown key %s", path, unknown[0])
	}
	if cfg.Token == "" {
		return Config{}, fmt.Errorf("%s: token is missing", path)
	}
	if cfg.AllowedUserID == 0 {
		return Config{}, fmt.Errorf("%s: allowed_user_id is missing", path)
	}
	return cfg, nil
}

// Client sends and receives messages through the Telegram Bot API. It
// implements channel.Channel.
//
// Send is safe to call from several goroutines. Receive remembers the last
// update it got, so only one goroutine may call it.
type Client struct {
	cfg        Config
	httpClient *http.Client
	// next is the id of the first update Receive has not seen.
	next int64
}

// New returns a Client for the bot and the user in cfg. It sends no request.
func New(cfg Config) *Client {
	cfg.APIURL = cmp.Or(strings.TrimRight(cfg.APIURL, "/"), "https://api.telegram.org")
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: httpTimeout,
			// A redirect would put the URL with the token into Referer.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Send sends the Markdown text to the allowed user as a rich message, with a
// button for each action under it. A tap on a button comes back from Receive
// with the Text of its action. That Text can have up to 56 bytes. When one
// is longer, Send returns an error and sends nothing.
//
// A text of more than 32768 bytes goes out as several messages. Send cuts it
// at a line break where it can and puts the buttons under the last message.
// An empty text sends nothing.
//
// Telegram finds no links or commands in the text by itself, so a path like
// /tmp stays plain text. Send turns every bare http or https URL outside of
// code into a link.
//
// When Telegram refuses a rich message, for example for a table with more
// than 20 columns, Send sends the same text again as plain messages of up to
// 4096 bytes.
//
// Send returns the id of every message that went out, also when a later one
// fails.
func (c *Client) Send(ctx context.Context, text string, actions ...channel.Action) ([]string, error) {
	for _, a := range actions {
		if len(a.Text) > maxActionBytes {
			return nil, fmt.Errorf("telegram: the action %q has %d bytes, the limit is %d", a.Label, len(a.Text), maxActionBytes)
		}
	}
	var ids []string
	parts := split(text, maxRichBytes)
	for i, part := range parts {
		var buttons []channel.Action
		if i == len(parts)-1 {
			buttons = actions
		}
		rich := map[string]any{"markdown": linkURLs(part), "skip_entity_detection": true}
		id, err := c.sendOne(ctx, "sendRichMessage", "rich_message", rich, buttons)
		// Telegram publishes no list of the reasons it refuses a rich
		// message. So every refusal gets a second try as plain text. A
		// network error gets none.
		if _, refused := errors.AsType[*refusal](err); refused {
			plain, plainErr := c.sendPlain(ctx, part, buttons)
			ids = append(ids, plain...)
			// When the plain text fails too, the error has both reasons.
			if plainErr != nil {
				err = errors.Join(err, plainErr)
			} else {
				err = nil
			}
		} else if err == nil {
			ids = append(ids, id)
		}
		if err != nil {
			return ids, err
		}
	}
	return ids, nil
}

// sendPlain sends text as plain messages with the buttons under the last
// one. It returns the ids of the messages that went out.
func (c *Client) sendPlain(ctx context.Context, text string, buttons []channel.Action) ([]string, error) {
	var ids []string
	parts := split(text, maxPlainBytes)
	for i, part := range parts {
		var under []channel.Action
		if i == len(parts)-1 {
			under = buttons
		}
		id, err := c.sendOne(ctx, "sendMessage", "text", part, under)
		if err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// sendOne sends one message with a send method of the Bot API and returns
// its id. field names the parameter of the method that takes content.
func (c *Client) sendOne(ctx context.Context, method, field string, content any, buttons []channel.Action) (string, error) {
	params := map[string]any{"chat_id": c.cfg.AllowedUserID, field: content}
	if len(buttons) > 0 {
		// One button in each row, so a long label is not cut.
		rows := make([][]map[string]string, len(buttons))
		for i, b := range buttons {
			rows[i] = []map[string]string{{"text": b.Label, "callback_data": c.mac(b.Text) + b.Text}}
		}
		params["reply_markup"] = map[string]any{"inline_keyboard": rows}
	}
	var sent struct {
		MessageID int64 `json:"message_id"`
	}
	if err := c.call(ctx, method, params, &sent); err != nil {
		return "", err
	}
	return strconv.FormatInt(sent.MessageID, 10), nil
}

// bareURL matches a bare URL. Its first alternatives match the places where
// a URL must stay as it is, so the URL in them is never matched alone. Those
// places are a code block, inline code, a Markdown link and text in <>.
var bareURL = regexp.MustCompile("(?s)```.*?```|`[^`\n]*`|\\[[^\\]\n]*\\]\\([^)\n]*\\)|<[^>\n]*>|https?://[^\\s<>()\\[\\]`]+")

// linkURLs turns every bare URL in a Markdown text into a link to itself.
// Punctuation right after a URL, like the dot at the end of a sentence,
// stays out of the link.
func linkURLs(text string) string {
	return bareURL.ReplaceAllStringFunc(text, func(m string) string {
		if !strings.HasPrefix(m, "http") {
			return m
		}
		link := strings.TrimRight(m, ".,;:!?'\"")
		return "[" + link + "](" + link + ")" + m[len(link):]
	})
}

// mac returns the MAC of the text of a button. It is HMAC-SHA256 keyed with
// the token, cut to 6 bytes and encoded as macLen base64url characters.
func (c *Client) mac(text string) string {
	h := hmac.New(sha256.New, []byte(c.cfg.Token))
	h.Write([]byte(text))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:6])
}

// split cuts text into parts of at most limit bytes. It cuts after the last
// line break that fits. A part with no line break is cut between two runes.
func split(text string, limit int) []string {
	var parts []string
	for len(text) > limit {
		cut := strings.LastIndexByte(text[:limit], '\n') + 1
		if cut == 0 {
			cut = limit
			for !utf8.RuneStart(text[cut]) {
				cut--
			}
		}
		parts = append(parts, text[:cut])
		text = text[cut:]
	}
	if text != "" {
		parts = append(parts, text)
	}
	return parts
}

// SetMenu sets the commands of the bot, which Telegram shows in the menu
// next to the text field. The Text of an action is the command and the Label
// is its description. A command has up to 32 lowercase letters, digits and
// underscores. A tap on a command sends it as a message with a "/" in front,
// like "/ls".
func (c *Client) SetMenu(ctx context.Context, actions ...channel.Action) error {
	commands := make([]map[string]string, len(actions))
	for i, a := range actions {
		commands[i] = map[string]string{"command": a.Text, "description": a.Label}
	}
	return c.call(ctx, "setMyCommands", map[string]any{"commands": commands}, nil)
}

// Receive waits up to 50 seconds for new messages and returns the ones the
// allowed user sent in the private chat with the bot. A tap of that user on
// a button in that chat comes back as a message with the Text of the action.
// Every other update is dropped with no answer. A message with no text, like
// a photo, comes back with an empty Text. When the wait ends with nothing
// new, Receive returns no messages and no error.
//
// Receive tells Telegram that the messages arrived before it returns them.
// A program that stops right after does not get them again when it starts.
func (c *Client) Receive(ctx context.Context) ([]channel.Message, error) {
	msgs, more, err := c.poll(ctx, pollSeconds)
	// Telegram forgets a batch only when a later call asks for what comes
	// after it. That call can bring new messages, which need one more call.
	for more && err == nil {
		var late []channel.Message
		late, more, err = c.poll(ctx, 0)
		msgs = append(msgs, late...)
	}
	if len(msgs) > 0 {
		return msgs, nil
	}
	return nil, err
}

// poll asks for the updates after the last one it got and waits up to
// timeout seconds for the first. It returns the messages of the allowed user
// and whether Telegram sent any update.
func (c *Client) poll(ctx context.Context, timeout int) (msgs []channel.Message, more bool, err error) {
	var updates []struct {
		UpdateID int64 `json:"update_id"`
		Message  struct {
			From struct {
				ID int64 `json:"id"`
			} `json:"from"`
			Chat struct {
				ID int64 `json:"id"`
			} `json:"chat"`
			Text    string `json:"text"`
			ReplyTo struct {
				MessageID int64 `json:"message_id"`
			} `json:"reply_to_message"`
		} `json:"message"`
		// Tap is a tap on a button. Message is the message the button is
		// under.
		Tap struct {
			ID   string `json:"id"`
			From struct {
				ID int64 `json:"id"`
			} `json:"from"`
			Message struct {
				Chat struct {
					ID int64 `json:"id"`
				} `json:"chat"`
			} `json:"message"`
			Data string `json:"data"`
		} `json:"callback_query"`
	}
	params := map[string]any{
		"offset":          c.next,
		"timeout":         timeout,
		"allowed_updates": []string{"message", "callback_query"},
	}
	if err := c.call(ctx, "getUpdates", params, &updates); err != nil {
		return nil, false, err
	}

	for _, u := range updates {
		c.next = u.UpdateID + 1
		// In a private chat the chat id is the id of the user.
		if tap := u.Tap; tap.From.ID == c.cfg.AllowedUserID && tap.Message.Chat.ID == c.cfg.AllowedUserID {
			// The app shows the button as busy until this call. When the
			// call fails the button stays busy for a while and the tap still
			// counts.
			c.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": tap.ID}, nil)
			// A text can make its own button with <tg-button>. Only the
			// buttons that sendOne made carry a valid MAC.
			if len(tap.Data) >= macLen && hmac.Equal([]byte(tap.Data[:macLen]), []byte(c.mac(tap.Data[macLen:]))) {
				msgs = append(msgs, channel.Message{Text: tap.Data[macLen:]})
			}
			continue
		}
		m := u.Message
		if m.From.ID != c.cfg.AllowedUserID || m.Chat.ID != c.cfg.AllowedUserID {
			continue
		}
		msg := channel.Message{Text: m.Text}
		if m.ReplyTo.MessageID != 0 {
			msg.ReplyTo = strconv.FormatInt(m.ReplyTo.MessageID, 10)
		}
		msgs = append(msgs, msg)
	}
	return msgs, len(updates) > 0, nil
}

// call posts params to a method of the Bot API and decodes the result into
// out. A nil out drops the result. The errors of call start with "telegram"
// and the name of the method. The URL has the token in it, so no error of
// call may hold the URL.
func (c *Client) call(ctx context.Context, method string, params map[string]any, out any) error {
	body, _ := json.Marshal(params) // numbers and strings always marshal
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.cfg.APIURL+"/bot"+c.cfg.Token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram %s: %w", method, withoutURL(err))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s: %w", method, withoutURL(err))
	}
	defer resp.Body.Close()

	var reply struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d: %w", method, resp.StatusCode, err)
	}
	if !reply.OK {
		return &refusal{method: method, description: reply.Description}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, out); err != nil {
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	return nil
}

// refusal is the error of a call that Telegram answered with ok false.
type refusal struct {
	method, description string
}

func (r *refusal) Error() string {
	return "telegram " + r.method + ": " + r.description
}

// withoutURL returns the cause of an error of net/http or net/url. Those
// errors are a *url.Error that has the whole URL in its text.
func withoutURL(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}
	return err
}
