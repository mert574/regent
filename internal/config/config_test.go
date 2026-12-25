package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeConfig(t, `
db  = "~/data/regent.db"
rex = "/opt/rex"
prompts      = "~/my-prompts"
max_children = 2
handbook     = "~/handbook"

[hosts.work]
server       = "https://work.example"
providers    = ["claude"]
note         = "work repos"
max_sessions = 9

[hosts.local]
providers = ["claude", "codex"]
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "data", "regent.db"); cfg.DB != want {
		t.Errorf("DB = %q, want %q", cfg.DB, want)
	}
	if cfg.Rex != "/opt/rex" {
		t.Errorf("Rex = %q", cfg.Rex)
	}
	if want := filepath.Join(home, "my-prompts"); cfg.Prompts != want || cfg.MaxChildren != 2 {
		t.Errorf("Prompts = %q, MaxChildren = %d, want %q and 2", cfg.Prompts, cfg.MaxChildren, want)
	}
	if cfg.Handbook != "~/handbook" {
		t.Errorf("Handbook = %q, want it as written", cfg.Handbook)
	}

	work, err := cfg.Host("work")
	if err != nil {
		t.Fatal(err)
	}
	if work.Name != "work" || work.Server != "https://work.example" || work.Note != "work repos" || work.MaxSessions != 9 {
		t.Errorf("work = %+v", work)
	}
	if !work.Allows("claude") || work.Allows("codex") {
		t.Errorf("work allows the wrong providers: %v", work.Providers)
	}

	local, err := cfg.Host("local")
	if err != nil {
		t.Fatal(err)
	}
	if local.Server != "" || !local.Allows("codex") || local.Note != "" || local.MaxSessions != 4 {
		t.Errorf("local = %+v", local)
	}
}

func TestLoadDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg, err := Load(writeConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".local", "share", "regent", "regent.db"); cfg.DB != want {
		t.Errorf("DB = %q, want %q", cfg.DB, want)
	}
	if cfg.Rex != "rex" {
		t.Errorf("Rex = %q, want rex", cfg.Rex)
	}
	if want := filepath.Join(home, ".config", "regent", "prompts"); cfg.Prompts != want || cfg.MaxChildren != 6 {
		t.Errorf("Prompts = %q, MaxChildren = %d, want %q and 6", cfg.Prompts, cfg.MaxChildren, want)
	}
	if cfg.Handbook != "" {
		t.Errorf("Handbook = %q, want none", cfg.Handbook)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"unknown top key", `colour = "red"`, "unknown key colour"},
		{"unknown host key", "[hosts.work]\nproviders = [\"claude\"]\nport = 1", "unknown key hosts.work.port"},
		{"no providers", "[hosts.work]\nserver = \"x\"", `host "work" has no providers`},
		{"unknown provider", "[hosts.work]\nproviders = [\"claude\", \"gemini\"]", `unknown provider "gemini"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tt.body))
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not have %q", err, tt.want)
			}
		})
	}
}

func TestHostUnknownNamesTheHosts(t *testing.T) {
	cfg, err := Load(writeConfig(t, "[hosts.work]\nproviders = [\"claude\"]\n[hosts.personal]\nproviders = [\"codex\"]"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = cfg.Host("wrok")
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), "personal, work") {
		t.Errorf("error %q does not name the hosts", err)
	}
}

func TestDefaultPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("REGENT_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if got, want := DefaultPath(), filepath.Join(home, ".config", "regent", "config.toml"); got != want {
		t.Errorf("home: got %q, want %q", got, want)
	}

	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	if got, want := DefaultPath(), "/xdg/regent/config.toml"; got != want {
		t.Errorf("xdg: got %q, want %q", got, want)
	}

	t.Setenv("REGENT_CONFIG", "/etc/regent.toml")
	if got, want := DefaultPath(), "/etc/regent.toml"; got != want {
		t.Errorf("env: got %q, want %q", got, want)
	}
}

func TestExampleFileLoads(t *testing.T) {
	cfg, err := Load("../../config.example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Hosts["work"].Allows("claude") || !cfg.Hosts["personal"].Allows("codex") {
		t.Errorf("hosts = %+v", cfg.Hosts)
	}
}
