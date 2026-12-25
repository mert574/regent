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
// it. A message from another account or from another chat is dropped with
// no answer.
//
// The token is part of the URL of every request. No error of this package
// has the token or the URL in its text.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/mert574/regent/internal/channel"
)

const (
	// maxMessageBytes is the size of the largest message Send makes.
	// Telegram allows 4096 UTF-16 units and a text never has more units than
	// bytes.
	maxMessageBytes = 4096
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
	baseURL    string
	httpClient *http.Client
	// next is the id of the first update Receive has not seen.
	next int64
}

// New returns a Client for the bot and the user in cfg. It sends no request.
func New(cfg Config) *Client {
	return &Client{
		cfg:     cfg,
		baseURL: "https://api.telegram.org",
		httpClient: &http.Client{
			Timeout: httpTimeout,
			// A redirect would put the URL with the token into Referer.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Send sends text to the allowed user as plain text. A text of more than
// 4096 bytes goes out as several messages, cut between runes. An empty text
// sends nothing. Send returns the id of every message that went out, also
// when a later one failed.
func (c *Client) Send(ctx context.Context, text string) ([]string, error) {
	var ids []string
	for text != "" {
		cut := len(text)
		if cut > maxMessageBytes {
			cut = maxMessageBytes
			for !utf8.RuneStart(text[cut]) {
				cut--
			}
		}
		var sent struct {
			MessageID int64 `json:"message_id"`
		}
		params := map[string]any{"chat_id": c.cfg.AllowedUserID, "text": text[:cut]}
		if err := c.call(ctx, "sendMessage", params, &sent); err != nil {
			return ids, err
		}
		ids = append(ids, strconv.FormatInt(sent.MessageID, 10))
		text = text[cut:]
	}
	return ids, nil
}

// Receive waits up to 50 seconds for new messages and returns the ones the
// allowed user sent in the private chat with the bot. Every other update is
// dropped with no answer. A message with no text, like a photo, comes back
// with an empty Text. When the wait ends with nothing new, Receive returns
// no messages and no error.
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
	}
	params := map[string]any{
		"offset":          c.next,
		"timeout":         timeout,
		"allowed_updates": []string{"message"},
	}
	if err := c.call(ctx, "getUpdates", params, &updates); err != nil {
		return nil, false, err
	}

	for _, u := range updates {
		c.next = u.UpdateID + 1
		m := u.Message
		// In a private chat the chat id is the id of the user.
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
// out. Its errors start with "telegram" and the name of the method. The URL
// has the token in it, so no error of call may hold the URL.
func (c *Client) call(ctx context.Context, method string, params map[string]any, out any) error {
	body, _ := json.Marshal(params) // numbers and strings always marshal
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/bot"+c.cfg.Token+"/"+method, bytes.NewReader(body))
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
		return fmt.Errorf("telegram %s: %s", method, reply.Description)
	}
	if err := json.Unmarshal(reply.Result, out); err != nil {
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	return nil
}

// withoutURL returns the cause of an error of net/http or net/url. Those
// errors are a *url.Error that has the whole URL in its text.
func withoutURL(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}
	return err
}
