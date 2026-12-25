# Hub plan

## What we build

One program on the home lab, the hub. Rex does everything else. It runs the terminals on each machine, shows them live on any machine and reports what each session is doing.

The hub is written in Go, on the latest stable version and with current idioms. It runs in its own LXC container on Proxmox under a normal user. The container has its own Rex server and joins Tailscale with the same `tag:homelab` that both Macs already accept. It is defined in `homelab-core` under `nix/hosts/` and always has the latest `claude` and `codex`. You do the sign-ins there yourself.

The program, its repo and its command are called `regent`. This file calls it the hub.

A session is a normal `claude` or `codex` CLI running in a Rex block. You open it in Rex and type whenever you want. The hub never hides it.

## Layers

There are three kinds of session.

- The main chat. You and the orchestrator talk here about high level things only. It does no task work itself. For each task it starts one lead session and hands the task over. When a lead brings a question up, it answers the lead itself or asks you in a short reworded form.
- A lead session, one per task. It plans, decides and knows the task well. It starts its own worker sessions, watches them, answers their questions and makes sure tests and separate validation sessions run. It comes back to the main chat only with things that matter at the high level.
- Worker sessions. They do the implementation and report to their lead.

## What the tests showed (25 Dec)

- The home lab reaches the Rex server on both Macs over Tailscale.
- The home lab types a prompt into a session on either Mac and reads the answer.
- Starting a CLI in a new Rex block works from the work Mac, on itself and on the personal Mac. Starting one from the home lab is not tested.
- Rex reports the state of Claude Code and Codex as events. The states are `idle`, `working`, `done` and `blocked`. A blocked session says if it waits for a permission or a question.
- A CLI session opens in the Claude desktop app with `claude --desktop --resume <id>`.

Not tested yet: Claude on the personal Mac (sign-in expired), any CLI on the home lab itself, a long running event stream, a real question from a session.

## Parts

1. **Session control.** A thin layer over the `rex` CLI. It starts a session on a host in a folder with a provider and a prompt. It sends text, reads the state, reads the transcript and stops the session. Fixed rules live here. Bypass permissions is always on. When Rex reports "trust this folder", it presses Enter. For Codex it waits two seconds before Enter.
2. **Registry.** One record per session with host, folder, provider, Rex block, CLI session id, state, its kind (main, lead or worker), the session that started it and who drives it (the hub or you).
3. **Routing rules.** A config file that says which machine and provider a task gets. Work goes to the work Mac with Claude and asks you before it uses Codex. Personal work goes to the personal Mac by default. The hub picks another machine when that one is busy or when the kind of work fits another one better. A Mac app build stays on a Mac. Work that needs a lot of local data stays where the data is. You can send any task to any machine by saying so. When a machine is offline it asks you.
4. **Orchestrator chat.** A CLI session on the home lab in its own Rex block. Its provider is a setting. Any CLI that reports its state to Rex can be used, which today means Claude Code and Codex. Gemini and a local OpenAI-compatible model come in once a CLI for them reports to Rex. It gets the `regent` command (`regent start`, `regent ls`, `regent send`, `regent stop`) and calls that. You talk to it in Rex from any machine.
5. **Watcher.** Listens to `rex events` on every host and updates the registry. When a worker is done or blocked on a question, it wakes that worker's lead. The lead answers if it knows the big picture and has the answer. It passes the question up only when it does not know and the step cannot be undone. The main chat then decides too. It answers the lead itself when it can. Otherwise it asks you, in its own words, short and easy to understand. It never forwards a question as it came. You count as away when your computers are offline, with five minutes without input from you as the backup signal. When you type in a session, the hub stops driving it until you give it back.
6. **Schedules.** Cron on the home lab runs `regent start` with a saved prompt. A job whose machine is offline waits. When the machine is back the job runs once, however many runs it missed.
7. **Channel bridge.** One small process per channel. It sends questions out and brings your replies and commands in. Telegram is the first one.
8. **Notes repo.** A private bare git repo for `~/.claude/knowledge` on a git server you host at home. The server gets set up before this step. Each machine clones the repo, pulls when a session starts and pushes after a save.

## Order

1. Session control and registry as a command line tool. Done when `regent start` on the home lab opens a Claude session on the work Mac that you can see in Rex and `regent ls` shows its state.
2. Routing rules and the orchestrator chat. Done when you describe a task in the chat and the right session starts on the right machine.
3. Watcher. Done when a finished or blocked session gets handled without you and the hub stops driving when you type.
4. Channel bridge. Done when a question reaches your phone and your reply goes into the session.
5. Schedules. Done when the two jobs you have today run from the hub.
6. Notes repo. Done when a note saved on one machine shows up on the others.

Step 1 is small and every later step uses it. Steps 4, 5 and 6 do not depend on each other.

## Decided

- The repo is `regent` on GitHub under `mert574`.
- The personal Mac is Codex only.
- Only CLIs that report their state to Rex are used.
- Telegram is the first channel. Only your own account may send commands.
- The registry is SQLite, so the bridge and cron can read it too.
- Opening a hub session in the Claude desktop app stays a manual step. The app and the Rex block would both hold it.

## Still open

- Which CLI reports to Rex for Gemini and for a local model. Codex pointed at a local endpoint is the first thing to try.
- How the hub reads "your computers are offline". The likely signal is that no Rex app is connected on any machine. This needs a test.
- How the hub sees that you typed. Rex should show the session going to `working` without the hub having sent anything. This gets tested in step 3.
- How the hub measures that a machine is busy.

## Risks

- The hub depends on the `rex` CLI and its status events. Rex is at version 1.0.1 and both can change.
- Typing into a terminal has timing quirks, like the Codex pause. Each CLI update can add one.
