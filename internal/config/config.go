// Package config reads the regent config file.
//
// The file is TOML. It lists the hosts regent may start sessions on and the
// providers each host may run:
//
//	db           = "~/.local/share/regent/regent.db"
//	rex          = "rex"
//	prompts      = "~/.config/regent/prompts"
//	max_children = 6
//
//	[hosts.work]
//	server       = "https://work-mac.example.ts.net"
//	providers    = ["claude"]
//	note         = "work repos"
//	max_sessions = 4
//
// Only the providers of a host are required. The values above are the
// defaults of the other keys, and a host has no server and no note by default.
// The key handbook and the tables orchestrator and away are not in the
// example. See Config.Handbook, Orchestrator and Away.
package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	defaultDB          = "~/.local/share/regent/regent.db"
	defaultRex         = "rex"
	defaultPrompts     = "~/.config/regent/prompts"
	defaultMaxChildren = 6
	defaultMaxSessions = 4
	defaultQuiet       = 5 * time.Minute
)

var knownProviders = []string{"claude", "codex"}

// Host is one machine with a Rex server.
type Host struct {
	// Name is the key of the host in the config file.
	Name string `toml:"-"`
	// Server is the value for rex -S. An empty Server means the Rex server
	// on the machine regent runs on.
	Server string `toml:"server"`
	// Providers lists the CLIs the host may run. Each one is "claude" or
	// "codex".
	Providers []string `toml:"providers"`
	// Note says in a few words what the host is for. A session reads it when
	// it picks a host.
	Note string `toml:"note"`
	// MaxSessions is how many live sessions the host may have at one time.
	MaxSessions int `toml:"max_sessions"`
}

// Allows reports whether the host may run provider.
func (h Host) Allows(provider string) bool {
	return slices.Contains(h.Providers, provider)
}

// Config is the content of a config file that Load has checked.
type Config struct {
	// DB is the path of the registry file. A leading "~" is already replaced
	// by the home folder.
	DB string `toml:"db"`
	// Rex is the name or path of the rex binary.
	Rex string `toml:"rex"`
	// Prompts is the folder with the named prompts. A leading "~" is already
	// replaced by the home folder.
	Prompts string `toml:"prompts"`
	// MaxChildren is how many live sessions one session may have started.
	MaxChildren int `toml:"max_children"`
	// Handbook is a folder with rules that a new lead or worker reads first.
	// It is kept as written in the file, "~" included, because the session
	// reads it on its own machine. Empty means there is no handbook.
	Handbook string `toml:"handbook"`
	// Hosts maps the name of each host to its settings.
	Hosts map[string]Host `toml:"hosts"`
	// Orchestrator holds the settings of the orchestrator chat.
	Orchestrator Orchestrator `toml:"orchestrator"`
	// Away says how the watcher tells that the user is away.
	Away Away `toml:"away"`
}

// Away is the [away] table. The user counts as away when every device is
// offline in Tailscale, or when the last message the user typed into a
// session is older than Quiet. Before the user typed into any session only
// the devices count, and with no devices the user is away.
type Away struct {
	// Devices are the Tailscale host names of the computers of the user. A
	// phone is not one of them. With no devices only Quiet counts.
	Devices []string `toml:"devices"`
	// Quiet is how long the user may type nothing and still count as at
	// the computer. It is 5 minutes when it is left out. In the file it is a
	// text like "5m".
	Quiet time.Duration `toml:"quiet"`
}

// Orchestrator is the [orchestrator] table. It says where and how
// "regent orchestrator" starts the chat with the user.
type Orchestrator struct {
	// Host is the host the chat runs on. By default it is the one host with
	// no server, which is the machine regent runs on.
	Host string `toml:"host"`
	// Provider is the CLI of the chat. It has no default, and the
	// orchestrator command needs it.
	Provider string `toml:"provider"`
	// Folder is the working folder of the chat. It is "~" by default. On a
	// host with no server a leading "~" is already replaced by the home
	// folder. A host with a server needs an absolute path.
	Folder string `toml:"folder"`
	// Model is the model of the chat. Empty means the default of the CLI.
	Model string `toml:"model"`
	// Prompt is the name of a prompt that goes after the role text of the
	// chat, for notes of your own. Empty means none.
	Prompt string `toml:"prompt"`
}

// DefaultPath returns the config file regent reads when no path is given.
// That is $REGENT_CONFIG when it is set, then
// $XDG_CONFIG_HOME/regent/config.toml when XDG_CONFIG_HOME is set, and
// ~/.config/regent/config.toml otherwise.
func DefaultPath() string {
	if p := os.Getenv("REGENT_CONFIG"); p != "" {
		return p
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "regent", "config.toml")
	}
	p, _ := expandHome("~/.config/regent/config.toml")
	return p
}

// Load reads and checks the config file at path.
//
// It returns an error when the file has a key it does not know, when a host
// has no providers and when a provider is not "claude" or "codex". A key
// that is missing gets its default value. For max_children and max_sessions
// a 0 counts as missing.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return nil, fmt.Errorf("%s: unknown key %s", path, unknown[0])
	}

	if cfg.DB == "" {
		cfg.DB = defaultDB
	}
	if cfg.DB, err = expandHome(cfg.DB); err != nil {
		return nil, fmt.Errorf("%s: db: %w", path, err)
	}
	if cfg.Rex == "" {
		cfg.Rex = defaultRex
	}
	if cfg.Prompts == "" {
		cfg.Prompts = defaultPrompts
	}
	if cfg.Prompts, err = expandHome(cfg.Prompts); err != nil {
		return nil, fmt.Errorf("%s: prompts: %w", path, err)
	}
	if cfg.MaxChildren == 0 {
		cfg.MaxChildren = defaultMaxChildren
	}
	if cfg.Away.Quiet == 0 {
		cfg.Away.Quiet = defaultQuiet
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Hosts)) {
		h := cfg.Hosts[name]
		if len(h.Providers) == 0 {
			return nil, fmt.Errorf("%s: host %q has no providers", path, name)
		}
		for _, p := range h.Providers {
			if !slices.Contains(knownProviders, p) {
				return nil, fmt.Errorf("%s: host %q has unknown provider %q, want %s",
					path, name, p, strings.Join(knownProviders, " or "))
			}
		}
		if h.MaxSessions == 0 {
			h.MaxSessions = defaultMaxSessions
		}
		h.Name = name
		cfg.Hosts[name] = h
	}
	if md.IsDefined("orchestrator") {
		if err := cfg.checkOrchestrator(); err != nil {
			return nil, fmt.Errorf("%s: orchestrator: %w", path, err)
		}
	}
	return &cfg, nil
}

// checkOrchestrator fills in the defaults of the [orchestrator] table and
// checks its host, its provider and its folder.
func (c *Config) checkOrchestrator() error {
	o := &c.Orchestrator
	if o.Host == "" {
		var local []string
		for _, name := range slices.Sorted(maps.Keys(c.Hosts)) {
			if c.Hosts[name].Server == "" {
				local = append(local, name)
			}
		}
		if len(local) != 1 {
			return fmt.Errorf("no host given and %d hosts have no server, set host", len(local))
		}
		o.Host = local[0]
	}
	host, err := c.Host(o.Host)
	if err != nil {
		return err
	}
	if o.Provider != "" && !host.Allows(o.Provider) {
		return fmt.Errorf("host %q does not allow %q", host.Name, o.Provider)
	}
	if o.Folder == "" {
		o.Folder = "~"
	}
	switch {
	case host.Server == "":
		// The chat runs on this machine, and Codex wants the real path.
		o.Folder, err = expandHome(o.Folder)
	case !strings.HasPrefix(o.Folder, "/"):
		err = fmt.Errorf("folder %q must be an absolute path, because host %q has a server", o.Folder, host.Name)
	}
	return err
}

// Host returns the host with the given name. The error for an unknown name
// lists the hosts that exist.
func (c *Config) Host(name string) (Host, error) {
	if h, ok := c.Hosts[name]; ok {
		return h, nil
	}
	names := slices.Sorted(maps.Keys(c.Hosts))
	return Host{}, fmt.Errorf("unknown host %q, known hosts: %s", name, strings.Join(names, ", "))
}

// expandHome replaces a leading "~" in p with the home folder of the user.
func expandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p, err
	}
	return filepath.Join(home, p[1:]), nil
}
