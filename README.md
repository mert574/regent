# regent

regent starts AI coding sessions (Claude Code and Codex) on other machines and keeps track of them. It talks to each machine through Rex, a terminal multiplexer, and saves one record per session in a SQLite file. Right now it is a small command line tool. The plan for the rest is in [docs/plan.md](docs/plan.md).

## Rules for every session

regent starts every session the same way. It sets no permission mode. That comes from the config of each machine.

- Claude gets `--disallowedTools AskUserQuestion` and a new session id.
- Codex gets a launch entry that trusts the folder it starts in.
- On a folder trust prompt regent picks the trust choice. That is "Yes, I trust this folder" in Claude and "Trust and continue" in Codex.
- On the Codex hooks review regent picks "Trust all and continue".
- Each of these prompts is answered once.
- Any other prompt gets no answer, like the Codex update offer or a permission request. The session shows as `blocked`.
- A one-word prompt is refused, because the CLI can read it as a subcommand.
- `send` is refused while a session is blocked.

## Setting up a machine

regent presses keys only as a fallback. What a CLI's own config can turn off belongs in that config, on the machine. These two files are the setup of one Linux machine.

`/etc/claude-code/managed-settings.json`

```json
{
  "env": {
    "CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY": "1",
    "DISABLE_ERROR_REPORTING": "1",
    "DISABLE_FEEDBACK_COMMAND": "1",
    "DISABLE_TELEMETRY": "1"
  },
  "permissions": {
    "defaultMode": "auto",
    "deny": ["AskUserQuestion"]
  },
  "spinnerTipsEnabled": false
}
```

`/etc/codex/config.toml`

```toml
approval_policy = "on-request"
sandbox_mode = "workspace-write"

[analytics]
enabled = false

[feedback]
enabled = false

[notice]
hide_rate_limit_model_nudge = true

[tui]
show_tooltips = false
```

They set the permission mode and turn off the question dialog, telemetry, surveys, feedback and tips. Folder trust has no global switch in either CLI, which is why regent has the trust rules above.

## Build

regent runs in a Linux container and needs no cgo.

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/regent
```

For the machine you are on, `go build ./cmd/regent` is enough. The host that runs regent needs the `rex` binary, and every target machine needs a Rex server with `claude` or `codex` installed.

## Config

Copy [config.example.toml](config.example.toml) to `~/.config/regent/config.toml` and put in your own hosts.

```toml
db  = "~/.local/share/regent/regent.db"   # optional, this is the default
rex = "rex"                               # optional, path of the rex binary

[hosts.work]
server    = "https://work-mac.example.ts.net"
providers = ["claude"]

[hosts.personal]
server    = "https://personal-mac.example.ts.net"
providers = ["codex"]
```

`server` is the value regent passes to `rex -S`. Leave it out for the local Rex server. `providers` lists the CLIs that host may run.

regent reads the file from `--config`, then `$REGENT_CONFIG`, then `$XDG_CONFIG_HOME/regent/config.toml`, then `~/.config/regent/config.toml`.

## Commands

Flags go before the other arguments. An id can be shortened to a prefix that only one session has.

### start

Starts a session in a folder on a host and prints its id and state. Everything after the flags is the prompt. With no prompt the CLI starts idle. A prompt of one word is refused.

```bash
regent start --host work --provider claude --folder /home/me/src/app fix the failing test in the parser
```

```
3fa91c working
```

`--kind` is `main`, `lead` or `worker` (the default). `--parent ID` records which session started this one. When regent answers a startup prompt, like the trust-folder question, it prints one line for it. A session that stops at a prompt regent does not answer is printed as `blocked`, with the kind and the id of the prompt.

### ls

Asks Rex for the state of every session, saves what changed and prints a table. `-a` also shows stopped and gone sessions.

```bash
regent ls
```

```
ID      HOST      PROVIDER  KIND    STATE                DRIVER  PARENT  FOLDER            CHANGED
3fa91c  work      claude    lead    done                 hub     -       /home/me/src/app  4m
b07e2d  personal  codex     worker  blocked:permission?  hub     3fa91c  /home/me/src/app  2h
```

A `?` after the state means the host did not answer, so the state is the last one regent saw. `gone` means the session no longer exists in Rex.

### send

Types text into a session and presses Enter. It asks Rex for the state first. A blocked session gets no text, because the Enter would answer the prompt it waits at. Answer that prompt in Rex, then send again.

```bash
regent send 3fa91c now run the whole test suite
```

### stop

Kills the Rex session and sets the record to `stopped`. It takes one or more ids.

```bash
regent stop 3fa91c b07
```
