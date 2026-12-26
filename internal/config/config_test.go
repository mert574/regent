package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	if cfg.Away.Quiet != 5*time.Minute || cfg.Away.Devices != nil {
		t.Errorf("Away = %+v, want 5m and no devices", cfg.Away)
	}
}

func TestLoadAway(t *testing.T) {
	cfg, err := Load(writeConfig(t, "[away]\ndevices = [\"laptop\", \"desk\"]\nquiet = \"90s\""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Away.Quiet != 90*time.Second || !slices.Equal(cfg.Away.Devices, []string{"laptop", "desk"}) {
		t.Errorf("Away = %+v", cfg.Away)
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

func TestLoadOrchestrator(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const hosts = `
[hosts.hub]
providers = ["codex"]

[hosts.work]
server    = "https://work.example"
providers = ["claude"]
`
	cfg, err := Load(writeConfig(t, "[orchestrator]\nprovider = \"codex\"\n"+hosts))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Orchestrator{Host: "hub", Provider: "codex", Folder: home}); cfg.Orchestrator != want {
		t.Errorf("defaults = %+v, want %+v", cfg.Orchestrator, want)
	}

	body := "[orchestrator]\nhost = \"work\"\nprovider = \"claude\"\nfolder = \"/home/me\"\nmodel = \"opus\"\nprompt = \"routing\"\n" + hosts
	if cfg, err = Load(writeConfig(t, body)); err != nil {
		t.Fatal(err)
	}
	if want := (Orchestrator{Host: "work", Provider: "claude", Folder: "/home/me", Model: "opus", Prompt: "routing"}); cfg.Orchestrator != want {
		t.Errorf("orchestrator = %+v, want %+v", cfg.Orchestrator, want)
	}

	// A file with no table has no orchestrator and needs no local host.
	if cfg, err = Load(writeConfig(t, "[hosts.work]\nserver = \"x\"\nproviders = [\"claude\"]")); err != nil || cfg.Orchestrator != (Orchestrator{}) {
		t.Errorf("no table: %+v, %v", cfg.Orchestrator, err)
	}

	for _, tt := range []struct{ body, want string }{
		{"[orchestrator]\nhost = \"nas\"\n" + hosts, `unknown host "nas"`},
		{"[orchestrator]\nprovider = \"claude\"\n" + hosts, `host "hub" does not allow "claude"`},
		{"[orchestrator]\nhost = \"work\"\n" + hosts, `folder "~" must be an absolute path`},
		{"[orchestrator]\n[hosts.work]\nserver = \"x\"\nproviders = [\"claude\"]", "0 hosts have no server"},
		{"[orchestrator]\nshell = \"zsh\"\n" + hosts, "unknown key orchestrator.shell"},
	} {
		if _, err := Load(writeConfig(t, tt.body)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: error %v, want %q", tt.body, err, tt.want)
		}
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
