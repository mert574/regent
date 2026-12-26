// Package channel defines how regent reaches its user away from the terminal.
//
// A Channel sends texts to one user and receives what that user writes back.
// Package telegram implements it with a Telegram bot.
package channel

import "context"

// Message is one message the user sent through a channel.
type Message struct {
	// ReplyTo is the id of the message this one answers. It is one of the
	// ids Send returned, or empty when the message answers none.
	ReplyTo string
	// Text is what the user wrote. It is empty for a message with no text,
	// like a photo.
	Text string
}

// Action is a choice the user can tap in place of typing a text.
type Action struct {
	// Label is what the user sees.
	Label string
	// Text is what the tap sends. Receive returns it as the Text of a
	// Message, the same as when the user types it. A tap in the menu of
	// SetMenu can put a "/" in front.
	Text string
}

// Channel sends texts to one user and receives the messages of that user.
type Channel interface {
	// Send sends text to the user with a button for each action under it.
	// The text is GitHub Flavored Markdown, so lines with no empty line
	// between them make one paragraph. A channel splits a text that is too
	// long for one message and puts the buttons under the last part. Send
	// returns the id of every message that went out, also when a later part
	// fails.
	Send(ctx context.Context, text string, actions ...Action) ([]string, error)
	// Receive waits for new messages and returns them oldest first. It
	// returns only messages of the user the channel is for. It returns each
	// message only once. A tap on a button comes back as a Message with the Text of
	// its action and no ReplyTo. When the wait ends with nothing new, Receive
	// returns no messages and no error.
	Receive(ctx context.Context) ([]Message, error)
	// SetMenu sets the actions the user can reach at any time without
	// typing. They take the place of the menu that was set before.
	SetMenu(ctx context.Context, actions ...Action) error
}
