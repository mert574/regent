// Package telegram reads the settings of a Telegram bot that talks to one
// user.
//
// The token of the bot and the id of the user are in a TOML file that only
// its owner can read:
//
//	token           = "123456789:replace-with-the-token-of-your-bot"
//	allowed_user_id = 0 # your own Telegram user id
//
// LoadConfig reads the file.
package telegram

import (
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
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
