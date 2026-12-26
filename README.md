# regent

regent starts AI coding sessions (Claude Code and Codex) on other machines and keeps track of them. It talks to each machine through Rex, a terminal multiplexer, and saves one record per session in a SQLite file. A session can use regent too. It can start other sessions, read their answers and send them messages. A job starts a session at a cron time. The plan for the rest is in [docs/plan.md](docs/plan.md).

## How sessions talk

A session has one of three kinds. `main` is the chat that talks to you. A `lead` owns one task. A `worker` does a part of a task for its lead.

**Who is calling.** Every session regent starts gets a random secret in the `REGENT_SENDER` variable of its environment. A `regent` call with that variable set comes from that session. A call without it comes from you at a shell and counts as main. A value that no session has is an error.

This stops mistakes. It does not stop a session that tries, because every call with no `REGENT_SENDER` is main and a session can unset the variable.

**Tags.** regent puts a tag at the very start of every text it types into a session. The tag is `[main]`, `[lead ID]` or `[worker ID]` and says who sent the text. No flag can change it. A message with no tag was typed by a person in the session itself.

A fourth tag, `[user]`, is for a text you send through a channel like a chat app while you are away. No flag or secret of the `regent` command can produce it. Only code inside the program can. `regent bridge` does it for what you write in Telegram.

**Role text.** A new session gets a short text in front of its brief. A job session is the one kind that gets none. It says who the session is, who it reports to and how to read the tags. It tells a lead or worker to end a report with a line that starts with `DONE:` and to ask with a line that starts with `QUESTION:`. A lead also learns how to start and read workers. Main learns how to pick a host, start one lead per task, answer the questions of its leads and ask you. The texts are in [cmd/regent/roles](cmd/regent/roles). With `handbook` set in the config, a line in front of the role text tells the session to read that folder first.

**Parents and caps.** The session that runs `start` becomes the parent of the new session. Main can start any kind, `job` included. A lead, a worker or a job session can start only a worker. A host takes at most `max_sessions` live sessions and a session has at most `max_children` live children. Live means every state but `stopped` and `gone`. regent counts before it starts the session, so starts that come in at the same moment can pass a cap together.

## Rules for every session

regent starts every session the same way. It sets no permission mode. That comes from the config of each machine.

- Claude gets `--disallowedTools AskUserQuestion` and a new session id.
- Codex gets a launch entry that trusts the folder it starts in, and `-c check_for_update_on_startup=false` so the update offer does not show.
- On a folder trust prompt regent picks the trust choice. That is "Yes, I trust this folder" in Claude and "Trust and continue" in Codex.
- On the Codex hooks review regent picks "Trust all and continue".
- Each of these prompts is answered once.
- Any other prompt gets no answer, like a permission request. The session shows as `blocked`.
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
db           = "~/.local/share/regent/regent.db"   # optional, this is the default
rex          = "rex"                               # optional, path of the rex binary
prompts      = "~/.config/regent/prompts"          # optional, folder of the named prompts
max_children = 6                                   # optional, live sessions one session may start
# handbook   = "~/handbook"                        # optional, folder of rules a new lead or worker reads first

[hosts.work]
server       = "https://work-mac.example.ts.net"
providers    = ["claude"]
note         = "work repos"
max_sessions = 4

[hosts.personal]
server    = "https://personal-mac.example.ts.net"
providers = ["codex"]
note      = "personal projects"
```

`server` is the value regent passes to `rex -S`. Leave it out for the local Rex server. `providers` lists the CLIs that host may run. `note` says what the host is for, so a lead can pick the right one. `max_sessions` is 4 when it is left out.

`handbook` is a folder with your own rules for the sessions. It has no default. When it is set, the first message of a new lead or worker starts with a line that tells it to read that folder before anything else. The session reads the folder on its own machine, so regent passes the value on as written and a `~` is the home folder there. Keep the folder at the same path on every machine.

The `[orchestrator]` table says where `regent orchestrator` starts the chat you talk to.

```toml
[orchestrator]
host     = "hub"       # optional, by default the one host with no server
provider = "codex"     # needed by regent orchestrator
folder   = "~"         # optional, this is the default
model    = "opus"      # optional, by default the CLI picks
prompt   = "routing"   # optional, a named prompt that goes after the role text
```

The host must allow the provider. On a host with no server a `~` in `folder` is the home folder of the machine regent runs on. A host with a server needs an absolute path. `prompt` names a file in the prompts folder for notes of your own, like where each kind of task goes.

regent reads the file from `--config`, then `$REGENT_CONFIG`, then `$XDG_CONFIG_HOME/regent/config.toml`, then `~/.config/regent/config.toml`.

## Channel

A channel is how regent reaches you when you are away from the terminal. Telegram is the only one for now. `notify` sends you a message and `bridge` reads what you write back.

Copy [telegram.example.toml](telegram.example.toml) to `telegram.toml` in the folder of the config file and run `chmod 600` on it. regent refuses the file when other users can read it.

```toml
token           = "123456789:replace-with-the-token-of-your-bot"
allowed_user_id = 0   # your own Telegram user id
# api_url       = "http://localhost:8081"   # optional, a Bot API server you run yourself
```

Write to @BotFather in Telegram, send `/newbot` and copy the token it gives you. Then open your new bot and press Start, because a bot can not write to you first.
For your user id, write one message to your bot, open `https://api.telegram.org/bot<token>/getUpdates` in a browser and read `from.id`.

The bot talks to that one account in its private chat. A message from anyone else gets no answer.

## Commands

Flags go before the other arguments. An id can be shortened to a prefix that only one session has.

### start

Starts a session in a folder on a host and prints its id and state. Everything after the flags is the brief. The first message of the session is the tag of the caller, the role text and the brief.

```bash
regent start --host work --provider claude --folder /home/me/src/app --kind lead --name fix-parser fix the failing test in the parser
```

```
3fa91c working
```

`--kind` is `main`, `lead` or `worker` (the default). When regent answers a startup prompt, like the folder trust prompt, it prints one line for it. A session that stops at a prompt regent does not answer is printed as `blocked`, with the kind and the id of the prompt.

`--goal` gives the session a condition it checks before it stops. Both CLIs have a `/goal` command for that.

```bash
regent start --host personal --provider codex --folder /home/me/src/app --goal "all tests pass" fix the failing test in the parser
```

Once the CLI is up, regent sends `/goal all tests pass, or you have asked a question and wait for the answer`. The second half lets a session stop to ask a question. The goal must be one line.

`--model` picks the model of the CLI. regent passes it on as `claude --model NAME` or `codex -m NAME` and saves it with the session. Without it the CLI uses its own default. A lead or a worker can not start a session on a model with `fable` in its name, in any case. Main can. A lead or a worker that starts Claude has to pass `--model`, because the default of Claude can be a Fable model.

```bash
regent start --host work --provider claude --folder /home/me/src/app --kind lead --model opus fix the failing test in the parser
```

The two CLIs take the command at different times. Claude takes `/goal` in the middle of a turn, so it gets the first message as its launch prompt and the goal after that. Codex takes it only while idle, so it starts with no prompt and gets the goal first, then the first message.

When the CLI still waits at a prompt after the startup wait, regent sends nothing. A Claude session has its first message already, so it keeps running and regent prints a line that says the goal was not set. A Codex session has nothing yet. regent stops it and the start fails with the state in the error.

`--name` gives the session a short name, like `fix-parser`. regent keeps the first few words of a-z and 0-9, in lowercase and joined by dashes. Without it regent makes one from the first words of the goal, else of the brief, else it takes the kind. The orchestrator is named `orchestrator` and a job session has the name of its job.

Main, a lead and a job each get a Rex session of their own, labelled with the name. Its first window is labelled with the kind, `lead`, `orchestrator` or the job name. A worker whose parent runs on the same host opens as a tab in the Rex session of its parent, labelled `worker: NAME`. The tab opens in the background, so it does not take your keyboard. A worker on another host gets a Rex session of its own, labelled with the name of its parent. When the Rex session of the parent is gone, the worker gets a new session.

regent first makes the Rex session or tab with the label `regent-ID` and renames it once Rex reports it runs. When the rename fails, the label stays `regent-ID` and start prints a line. The role text asks a session to keep its labels. A session can still rename itself, and Codex does after its first task because Rex's guide for agents tells it to. regent finds a session by its Rex ids, so nothing breaks when that happens.

### ls

Asks Rex for the state of every session, saves what changed and prints a table. `-a` also shows stopped and gone sessions.

```bash
regent ls
```

```
ID      NAME          HOST      PROVIDER  KIND    STATE                DRIVER  PARENT  FOLDER            CHANGED
3fa91c  fix-parser    work      claude    lead    done                 hub     -       /home/me/src/app  4m
b07e2d  parser-tests  personal  codex     worker  blocked:permission?  hub     3fa91c  /home/me/src/app  2h
```

A `?` after the state means the host did not answer, so the state is the last one regent saw. `gone` means the session no longer exists in Rex.

### hosts

Prints every host with its providers, its live sessions out of its cap and its note.

```bash
regent hosts
```

```
HOST      PROVIDERS  SESSIONS  NOTE
personal  codex      1/4       personal projects
work      claude     1/4       work repos
```

The count comes from the states regent saved last. `regent ls` brings them up to date.

### read

Prints the last answer of a session. It comes from the transcript file the CLI itself writes on its machine, so it is the whole answer and has no screen layout in it. When the session has not answered yet, `read` says so and exits with 1. Rex can report a session `done` a moment before the CLI writes the end of the turn. So when Rex reports `done`, the read waits up to 10 seconds for the record that ends the turn. The watcher reads that way too.

```bash
regent read b07e2d
```

A Codex session has no id that regent knows at the start. The first read finds its transcript by the folder and the start time, then saves the id. For that the hub and the host need the same time zone. That read skips the transcripts whose ids other sessions already have, so two Codex sessions that start in one folder at the same time each find their own. The first read also copies that day's Codex transcripts from the host to a temp folder on the hub and deletes them after. A read copies the transcript with `rex cp`, which needs an open Rex session on the host. When the host has none, regent opens a short session named `regent-copy-*` for the copy and kills it right after.

### send

Types the tag of the caller and a text into a session and presses Enter. It asks Rex for the state first. A blocked session gets no text, because the Enter would answer the prompt it waits at. Answer that prompt in Rex, then send again.

Before it types, it reads the screen and checks that the input line of the CLI is empty. A grey or faint hint in an empty line counts as empty. While the line has text, `send` looks again every 2 seconds and after 90 seconds fails with nothing sent. It never clears or sends your half line. A screen with no input line, like a dialog, counts as busy too. Codex needs a 2 second pause before the Enter. After it, regent reads the line again and presses Enter only when the line shows the message and nothing else. Spaces and line breaks are not compared, because the line wraps. A long text can show as the note `[Pasted Content N chars]`, and a text taller than the box shows only its end, so an edit in the part out of view is not seen. If you typed into the line during the pause, regent leaves it as it is, unsent, and `send` fails without trying again. The watcher then counts the text as passed on, so it never types it twice. A key that comes in the moment between that last look and the Enter still goes in with the message. The start of a session waits up to 10 seconds the same way before it sends the goal, and for Codex the first message.

```bash
regent send 3fa91c now run the whole test suite
```

`--prompt NAME` sends a named prompt in place of a text. That is the file `NAME.md` in the prompts folder, sent word for word after the tag. It keeps the texts you send often in one place. [examples/prompts/review.md](examples/prompts/review.md) is an example.

```bash
mkdir -p ~/.config/regent/prompts
cp examples/prompts/review.md ~/.config/regent/prompts/
regent send --prompt review 3fa91c
```

A session you typed in is yours. Another session can not send it anything until you hand it back with `regent drive`. A send from a shell or from the bridge still goes in.

### stop

Kills the Rex session and sets the record to `stopped`. It takes one or more ids. A worker in a tab loses only its tab. Killing a Rex session also ends the worker tabs in it, so those records are set to `stopped` too. Every live session that a stopped session started stops with it, at any depth, in a tab or in its own Rex session. A session that is already stopped or gone does not end the search, because the sessions it started can still run. When one of them fails to stop, it keeps its own children, the others still stop and the command exits 1.

```bash
regent stop 3fa91c b07
```

### orchestrator

Starts the chat you talk to, a session of kind main, with the settings of the `[orchestrator]` table. When a live session of kind main exists it prints that id and starts nothing. Only main can run it.

```bash
regent orchestrator
```

```
5d02aa idle
```

The chat gets its own role text. It tells the chat to do no task work, to start one lead per task on the right host and to answer the questions of its leads, or to ask you in its own words.

### watch

Watches the sessions until it gets a signal. It looks every 10 seconds, and `--every` changes that. Only main can run it. Run it on the hub next to the bridge, for example as a systemd service.

```bash
regent watch --every 10s
```

Each look does four things.

1. It asks Rex for the state of every live session, like `ls`.
2. When a session is newly `done`, it reads the last answer and sends it to the parent of the session under the tag of that session, so the parent sees `[worker b07e2d]` in front of it. A session in `error` or `gone` sends one short line instead. `idle` never counts as finished.
3. When you typed into a session, the session becomes yours. `ls` shows `user` under DRIVER, and the watcher sends it nothing and passes nothing on from it.
4. It starts the waiting jobs, like `job tick`.

The parent is the session that started it. Without a live one it is the live session of kind main. With no main the answer goes to you through the channel, and a reply goes into the session. A parent you drive is passed over in the same way. A parent that is busy gets the text at a later look, and a parent gets one text per look. So does a parent with a half typed line in it, and the text waits until you send or clear that line. A text for main ends with a line that says if you are away. regent saves a marker of every answer it passed on, so nothing goes out twice, also after a restart. A text that waits for a busy parent is saved too, so it still goes out after a restart. When the watcher starts, it marks what each session with no marker and no waiting text shows at that moment, so nothing from before goes out.

You typed into a session when a message there has no sender tag. regent reads the transcript of the CLI for that, and only when the state changed. The `/goal` that `start` types is not yours, and neither are tool results, notes of the CLI and command output. In the chat of kind main a message from you counts too, but the chat stays with the hub.

You count as away when every one of your computers is offline in Tailscale, or when your last message in any session is older than `quiet`. Before you typed into any session only Tailscale counts, and with no `devices` you count as away. A failed `tailscale` call counts as online. Away only picks where a question for you goes. The chat of kind main answers every question of a lead it can decide itself, and asks you only the rest.

```toml
[away]
devices = ["laptop", "desk"]   # Tailscale host names of your computers, not the phone
quiet   = "5m"                 # optional, this is the default
```

The watcher prints one line to stderr for each thing it did, like an answer it sent, a driver that changed, a job that started or an error. It prints a line when you go away or come back.

### drive

Gives a session you took over back to regent. The watcher drives it again from its next answer.

```bash
regent drive b07e2d
```

### job

A job starts a session at the times of a cron spec. The brief of the session is a named prompt, the file `NAME.md` in the prompts folder that `send --prompt` reads too. regent reads the file when the job runs.

```bash
regent job add --cron "0 3 * * *" --host work --provider claude --folder /home/me/src/app --prompt review nightly
```

```
nightly next run 2026-12-27 03:00
```

The spec has the five cron fields, which are minute, hour, day of month, month and day of week. The times are in the local time of the machine regent runs on. A word like `@daily` or `@every 2h` works in place of the five fields. `CRON_TZ=Zone` in front of the fields sets another time zone, like `CRON_TZ=Europe/Berlin 0 3 * * *`. A time in the hour the clock skips in spring does not run on that day.

The name of a job is one word. Without `--host`, regent picks the host when the job runs. It takes the host that allows the provider and has the fewest live sessions.

Only main can add, remove and run jobs. That is you at a shell or a session of kind `main`. A lead, a worker or a job session can run `job ls`.

A job session has the kind `job`. It comes from main and has no parent. It gets no role text and no handbook line, only the tag and the prompt. It has the same limits as a lead or a worker. The watcher passes its answer on only when the answer has a line that starts with `QUESTION:`, and then to main or to you like a lead with no parent. Its other answers, errors and its end go nowhere. Nothing tells a job session about `QUESTION:`, so a prompt that may need to ask you has to say "end with a line that starts with QUESTION: when you need an answer".

`regent job ls` prints the jobs.

```
NAME     CRON        HOST  PROVIDER  FOLDER            PROMPT  NEXT              WAITING  LAST  RESULT
nightly  0 3 * * *   work  claude    /home/me/src/app  review  2026-12-27 03:00  -        21h   3fa91c
report   30 8 * * 1  -     codex     /home/me/src/app  report  2026-12-28 08:30  2h       -     -
```

`NEXT` is the next run. `WAITING` is how long a job waits for a host. `LAST` is how long ago the last run ended. `RESULT` is the session that run started. When the start failed it is the error.

A job waits when its time came and no host can take it. A host can not take it when its Rex server does not answer or when it has `max_sessions` live sessions. regent asks Rex for the state of the live sessions first, so a session that ended does not count. The job runs once when a host is back, however many of its times passed while it waited. A start that fails on a host that answered ends that run. The error shows under `RESULT` and the job runs again at its next time.

A job session stays live after its work is done. A live session takes a place on its host. So before a job runs, regent stops the session of its last run when that session is `done` or `idle` and prints a line for it. A last session that still works, waits at a prompt or has a live worker stays. The new run starts next to it.

`regent job run nightly` runs a job now. It prints the session it started or the reason the job waits. It also starts every other job that waits at that moment, prints their lines and returns their errors. `regent job rm nightly` removes a job.

#### The timer

`regent job tick` starts the jobs. A timer has to run it every minute. `regent watch` also starts the waiting jobs on each look, but only the tick makes a job wait when its time comes. Each run makes the jobs wait whose time came and starts every waiting job that has a host. It prints one line for each session it starts or stops and nothing else. It exits with 1 when a start failed or the `rex` binary is missing.

One timer is enough for all jobs. It stays the same when you add a job. These two systemd units are an example.

`/etc/systemd/system/regent-tick.service`

```ini
[Unit]
Description=regent job tick

[Service]
Type=oneshot
User=me
Environment=PATH=/usr/local/bin:/usr/bin:/bin
ExecStart=/home/me/.local/bin/regent job tick
```

`/etc/systemd/system/regent-tick.timer`

```ini
[Unit]
Description=run regent job tick every minute

[Timer]
OnCalendar=*:*:00
AccuracySec=1s

[Install]
WantedBy=timers.target
```

`AccuracySec=1s` is needed. The systemd default is one minute, so the timer could fire up to a minute late.

The service needs the same environment as a `regent` call at your shell. That is `HOME`, a `PATH` with the `rex` binary and every variable your Rex setup uses, like `REX_RUNTIME_DIR`. Without those, `rex` can talk to another Rex server than the one your sessions are on. A full path in the `rex` key of the config works in place of the `PATH`.

A tick can take longer than a minute, because a session needs up to 30 seconds to start. Two ticks that run at the same time start a job once.

### notify

Sends a text to you through the channel and prints `notified`. With `--session ID` the text starts with the name and the id of the session. Your reply to that message goes into the session.

```bash
regent notify --session 3fa "the tests fail, should I fix them or stop?"
```

This is the message you get.

```
[fix-login 3fa91c] the tests fail, should I fix them or stop?
```

A session from before names existed shows only its id, like `[3fa91c]`.

A session that calls `notify` with no `--session` means itself, so its message starts with its own name and id. That is how a session asks you something. Your reply is typed into the session that asked. A call from your shell with no `--session` is about no session and has no id in front.

The text is Markdown, so a table, a list or a code block shows the way it does on GitHub. Lines with no empty line between them are one paragraph.

With `--option` the message gets a button for each answer you can give. A tap types the text of the button into the session, the same as a reply does. An option needs a session. Its text can have up to 44 bytes. Flags go before the text.

```bash
regent notify --session 3fa --option "Fix them" --option "Stop" "the tests fail, what now?"
```

An empty text is refused. A text that is too long for one Telegram message arrives as several messages.

### bridge

Reads your messages from the channel and answers them. It runs until you stop it, so start it once on the host that runs regent.

```bash
regent bridge
```

A reply to a message that regent sent you about a session is typed into that session, the same way `send` does it. The text gets the tag `[user]` in front, so the session knows it is your word. A message about a session starts with its name and id, like `[fix-login 3fa91c]`.

Any other message is a command. The first word can have a `/` in front. It can also start with a capital letter, which a phone keyboard adds by itself.

```
ls
ls -a
read 3fa
send 3fa now run the whole test suite
stop 3fa91c b07
```

The text after `send ID` keeps its line breaks. The answer is what the command prints on the command line or its error. Only `ls` answers with a table of its own, which is shown below. An answer to `read` or `send` starts with the name and id of the session, so you can reply to it too.

You rarely have to type a command, because every answer has buttons under it.

| Answer | Buttons |
|---|---|
| `ls` | one with the name and state of each live session, which reads it, and `Refresh` |
| `read`, `send`, a reply | `Read`, `Stop` and `Sessions` |
| `stop`, the help text | `Sessions` |

`Stop` stops the session at once and does not ask first. The menu of the bot has `/ls` and `/help`. The bridge sets it when it starts.

Answers are rich messages. `ls` is a table with the id, name, kind, state, host, folder name and age of each session. `read` shows the Markdown of the session with its tables and code blocks. When Telegram refuses a rich message, the bridge sends the same text as a plain message. A path like `/tmp` stays plain text. A URL that starts with `http://` or `https://` is a link, except in code.

A message that is no command gets a short help text. That goes for a photo, a voice message and a sticker too.

A command has 2 minutes. After that the bridge stops it and the answer says so.

Messages you sent while the bridge was down are handled when it starts. A message the bridge was working on when it stopped is not handled again, so send that one again.

When Telegram can not be reached the bridge prints one line and tries again after 5 seconds.

## regent on the other machines

The registry is on one machine, the hub. A session on another machine still needs the `regent` command, for example a lead that starts a worker. [scripts/regent-remote](scripts/regent-remote) is a thin `regent` for those machines. It runs the real regent on the hub over ssh and passes the arguments and `REGENT_SENDER` along.

```bash
install -m 755 scripts/regent-remote ~/.local/bin/regent
```

The machine needs bash for the script and ssh access to the hub with no password prompt. The script quotes the arguments the way bash does, so the login shell of the ssh user on the hub has to read bash quoting. The ssh host is `hub`. Set `REGENT_HUB` to use another name.

The script refuses to run without `REGENT_SENDER`, so a session that lost its environment gets an error. The regent on the hub has no such check. A call there with no `REGENT_SENDER` is main.
