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

// Channel sends texts to one user and receives the messages of that user.
type Channel interface {
	// Send sends text to the user. A channel splits a text that is too long
	// for one message. Send returns the id of every message that went out,
	// also when it returns an error for a later one.
	Send(ctx context.Context, text string) ([]string, error)
	// Receive waits for new messages and returns them oldest first. It
	// returns only messages of the user the channel is for and it returns
	// each message at most once. When the wait ends with nothing new it
	// returns no messages and no error.
	Receive(ctx context.Context) ([]Message, error)
}
