# Hub plan

## What we build

One program on the home lab, the hub. Rex does everything else. It runs the terminals on each machine, shows them live on any machine and reports what each session is doing.

The hub is written in Go, on the latest stable version and with current idioms. It runs in its own LXC container on Proxmox under a normal user. The container has its own Rex server and joins Tailscale with the same `tag:homelab` that both Macs already accept. It is defined in `homelab-core` under `nix/hosts/` and always has the latest `claude` and `codex`. You do the sign-ins there yourself.

The program, its repo and its command are called `regent`. This file calls it the hub.

A session is a normal `claude` or `codex` CLI running in a Rex block. You open it in Rex and type whenever you want. The hub never hides it.

## Layers

There are three kinds of session.

- The main chat. You and the orchestrator talk here about high level things only. It does no task work itself. For each task it starts one lead session and hands the task over. When a lead brings a question up, it answers the lead itself or asks you in a short reworded form.
- A lead session, one per task. It plans, decides and knows the task well. It starts its own worker sessions, watches them, answers their questions and makes sure tests and separate validation sessions run. It comes back to the main chat only with things that matter at the high level. It steers its workers with your own prompts for the simplification pass, the split into commits, the API and documentation pass and handoffs. The main chat can use them on a lead too. Each prompt has a name and `regent` sends it word for word, like `regent send --prompt simplify <session>`, so no session retypes one from memory. A prompt goes out only when the work is at that point. The prompts live in a folder on the hub and never go into the public repo.
- Worker sessions. They do the implementation and report to their lead.

A scheduled job starts a fourth kind, a job session. It gets only its saved prompt and no role text. Its answer goes up only when it asks a question.

Questions go one layer up as plain text, never through a question dialog. A worker asks its lead, a lead asks the main chat and only the main chat asks you.

## What the tests showed

- The hub reaches the Rex server on both Macs over Tailscale, and each Mac reaches the hub over ssh.
- `regent start` on the hub opens a Claude session on the work Mac and a Codex session on the personal Mac. `regent ls` shows them go from `working` to `done`.
- Rex reports the state of Claude Code and Codex. The states are `idle`, `working`, `done`, `blocked` and `error`. A blocked session says if it waits for a permission, a question or a sign-in. Startup prompts in Codex come with an id, like `startup/trust`.
- Text with a line break arrives as one message in both CLIs.
- `rex cp` copies a file from another machine without opening a terminal there. Both CLIs keep a transcript file per session.
- Both CLIs have a `/goal` command, and both start working the moment a goal is set. Claude takes `/goal` in the middle of a turn. Codex reads it as plain text there. So Claude gets its first message before the goal and Codex after it.
- Claude stores a long pasted message inside a wrapper. `regent` types the sender tag in front of the paste, so the tag is the first thing in the stored message.
- A lead on the work Mac started a Codex worker on the personal Mac with a goal, read its answer and sent it a named prompt.
- Codex gives its Rex session a new label after the first task. `regent` finds a session by its Rex id.
- A CLI session opens in the Claude desktop app with `claude --desktop --resume <id>`.
- A systemd timer that runs `regent job tick` every minute started test jobs on the hub and on the work Mac at their times. A job for a host that did not answer waited through two of its times and ran once when the host answered.
- `regent orchestrator` starts a Codex main chat on the hub, and Codex calls `regent` from there with no sandbox problem. Given a task for the work Mac, main started a Claude lead on Opus with `--model`. The lead's question reached main under the lead's tag through `regent watch`, main answered it alone, and the lead's `DONE:` came back the same way.
- Typing into a lead made the watcher hand it to you. Its next answer was not passed on, a `regent send` from main was refused, and `regent drive` gave it back.
- Inside a Rex block `rex` finds a block of another session only when `REX_BLOCK` is not set. `regent` runs `rex` without it, so a call from main or a lead sees every session.
- Rex gives each status report a time, and the time does not move while a session works. The watcher uses it to see a second `done` between two looks.
- Claude marks text you typed with the origin `human`. The message that keeps a Claude goal going has no origin, so it does not count as you. Codex saves `/goal` as a plain user message and in our runs ended a goal after one turn without a message of its own, so there was no continuation to tell apart.

Not tested yet: Claude on the personal Mac, a long running event stream, a session that stops at a permission prompt in auto mode.

## Parts

1. **Session control.** A thin layer over the `rex` CLI. It starts a session on a host in a folder with a provider and a prompt. It sends text, reads the state, reads the transcript and stops the session. Fixed rules live here. Prompts are turned off in each CLI's own config on every machine where a setting exists. The hub presses a key only for a prompt that has no setting. The permission mode comes from each machine's own config. Sessions start with the question dialog turned off, so a session asks in plain text at the end of its turn and gets a plain message back. For Claude Code that is `--disallowedTools AskUserQuestion`. Codex gets the folder marked as trusted and its update offer turned off in its launch command. Claude Code has no setting for folder trust, so when its trust question shows the hub picks "Yes, I trust this folder". When Codex shows "Hooks need review", it picks trust. For Codex it waits two seconds before Enter. A session can start with a goal, which is the "done when" line of its brief. The hub sends it as `/goal <condition>` and the CLI keeps working until the condition holds. Every goal also ends when the session has asked its lead a question, so a session that needs an answer stops and waits. `regent read` prints the last answer of a session, taken from the CLI's own transcript file on that machine. Each Mac gets a thin `regent` that runs the real one on the hub over ssh, so a lead on a Mac can start and read its own workers. A session knows who it is and a worker it starts gets it as its parent. Every text the hub or a lead sends starts with a short sender tag like `[lead 3fa91c]`. The record is written as soon as the Rex block exists. A cap limits the sessions per host and per task.
2. **Registry.** One record per session with host, folder, provider, Rex block, CLI session id, state, its kind (main, lead, worker or job), the session that started it and who drives it (the hub or you).
3. **Routing rules.** There is no rules engine. The hosts config lists each machine with its providers and a line of plain text about what it is for. The orchestrator decides from that and from its instructions. Work goes to the work Mac with Claude and asks you before it uses Codex. Personal work goes to the personal Mac by default. The hub picks another machine when that one is busy or when the kind of work fits another one better. A Mac app build stays on a Mac. Work that needs a lot of local data stays where the data is. You can send any task to any machine by saying so. When a machine is offline it asks you.
4. **Orchestrator chat.** A CLI session on the home lab in its own Rex block. Its provider is a setting. Any CLI that reports its state to Rex can be used, which today means Claude Code and Codex. Gemini and a local OpenAI-compatible model come in once a CLI for them reports to Rex. It gets the `regent` command and calls that. You talk to it in Rex from any machine.
5. **Watcher.** A loop on the hub that asks every host for the state of its sessions and updates the registry. With the question dialog off, a question and a finished task both end as `done`. So the watcher reads the session's last answer to tell them apart and then wakes that worker's lead. A Codex session that starts shows `idle` for a moment before `working`, so `idle` alone never counts as finished. The lead answers if it knows the big picture and has the answer. It passes the question up only when it does not know and the step cannot be undone. The main chat then decides too. It answers the lead itself when it can. Otherwise it asks you, in its own words, short and easy to understand. It never forwards a question as it came. You count as away when your computers are offline, with five minutes without input from you as the backup signal. A message without a sender tag is yours. From then on the hub stops driving that session until you give it back.
6. **Schedules.** A job is a record in the registry with a cron spec, a host, a provider, a folder and a named prompt. One timer on the home lab runs `regent job tick` every minute. The tick makes every job wait whose time came and then starts the waiting jobs through the same code as `regent start`. A job whose machine does not answer or is full keeps waiting in its own record. It runs once when the machine is back, however many runs it missed. Before a job runs, the hub stops the session of its last run when that one is finished. The waiting jobs are started by one function that knows nothing about cron, so the watcher loop can call it too.
7. **Channel bridge.** One small process per channel. It sends questions out and brings your replies and commands in. Telegram is the first one.
8. **Notes repo.** A private bare git repo for `~/.claude/knowledge` on a git server you host at home. The server gets set up before this step. Each machine clones the repo, pulls when a session starts and pushes after a save.

## Order

1. Session control and registry as a command line tool. Done when `regent start` on the home lab opens a Claude session on the work Mac that you can see in Rex and `regent ls` shows its state.
2. Sessions can talk back. `regent read`, the thin `regent` on both Macs, the sender tag, the session cap, the early record, goals, named prompts and the role text for a lead and a worker. Done when a lead on the work Mac starts a worker on the personal Mac with a goal, reads its answer and sends it a named prompt.
3. Orchestrator chat and watcher together. The watcher starts as a loop that asks for states. Done when you describe a task in the chat, the right session starts on the right machine, and a finished or asking session gets handled without you. The hub stops driving when you type.
4. Channel bridge. Done when a question reaches your phone and your reply goes into the session.
5. Schedules. Done when the two jobs you have today run from the hub.
6. Notes repo. Done when a note saved on one machine shows up on the others.

Steps 1, 2 and 3 are done. Step 3 has `regent orchestrator`, `regent watch` and `regent drive`. The bridge needs the watcher. Steps 5 and 6 do not depend on each other.

## Decided

- The repo is `regent` on GitHub under `mert574`.
- The personal Mac is Codex only.
- Only CLIs that report their state to Rex are used.
- Telegram is the first channel. Only your own account may send commands.
- The registry is SQLite, so the bridge and cron can read it too.
- A session commits without asking. A push needs approval from you or from the main chat. A lead or a worker cannot approve one. A force push needs your own word. A git hook checks this by the sender tag.
- Opening a hub session in the Claude desktop app stays a manual step. The app and the Rex block would both hold it.

## Still open

- Which CLI reports to Rex for Gemini and for a local model. Codex pointed at a local endpoint is the first thing to try.
- What happens when the hub or the watcher types into a session while you are halfway through a line there, main included.
- Rex can say `done` before the CLI wrote the last line of its transcript. The watcher then reads the answer before it.
- Two Codex sessions that start in one folder at the same time can get each other's transcript, when the first read of one comes before the other's id is saved.
- You count as away when you never typed into any session, because no time of your input is saved yet.
- A gone or error line that waits for a busy parent is lost when the watcher restarts.
- How Codex saves the message that keeps a goal going, once it runs a goal past one turn.
- Codex gives its Rex session a new label although the role text asks it to keep the label. Rex's guide for agents wins there.
- Workers on the same machine as their lead could open as windows inside the lead's Rex session, so your session list stays short. Not tried.

Answered since the first version:

- Offline comes from `tailscale status`, which gives online or last seen for each machine.
- You typed means a message without a sender tag.
- Busy is the number of sessions in `working` on that host in the registry.
- `regent read` on a host with no open Rex session opens a short one for `rex cp` and kills it after.
- The orchestrator calls `regent` from inside Codex on the hub without trouble.
- Codex has no flag for a session id. `regent read` finds the transcript by start time and folder the first time and saves its id.

## Risks

- The hub depends on the `rex` CLI and its status reports. Rex is at version 1.0.1 and both can change.
- Typing into a terminal has timing quirks, like the Codex pause. Each CLI update can add one.
- The hub reads transcript files whose format the CLIs can change without notice.
