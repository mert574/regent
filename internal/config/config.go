// Package config reads the regent config file.
//
// The file is TOML. It lists the hosts regent may start sessions on and the
// providers each host may run:
//
//	db  = "~/.local/share/regent/regent.db"
//	rex = "rex"
//
//	[hosts.work]
//	server    = "https://work-mac.example.ts.net"
//	providers = ["claude"]
//
// The db and rex keys are optional.
package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	defaultDB  = "~/.local/share/regent/regent.db"
	defaultRex = "rex"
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
	// Hosts maps the name of each host to its settings.
	Hosts map[string]Host `toml:"hosts"`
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
// has no providers and when a provider is not "claude" or "codex". A db or
// rex key that is missing gets its default value.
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
		h.Name = name
		cfg.Hosts[name] = h
	}
	return &cfg, nil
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
