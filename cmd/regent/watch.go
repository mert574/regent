package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mert574/regent/internal/channel"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

// watchEvery is how long the watcher waits between two looks at the
// sessions, unless --every says otherwise.
const watchEvery = 10 * time.Second

// tagRE matches a sender tag at the start of a text, with the space that
// follows it.
var tagRE = regexp.MustCompile(`^\[(main|user|(lead|worker|job) [0-9a-f]+)\] `)

// questionRE matches a line that starts with QUESTION:, the way a session
// asks for an answer.
var questionRE = regexp.MustCompile(`(?m)^QUESTION:`)

// watcher is the state of "regent watch" between two ticks. The markers and
// the texts that wait are also in the registry, so they outlive the process.
type watcher struct {
	a *app
	// log gets one line for each thing the watcher did.
	log io.Writer
	// open opens the channel the first time a text has to go to the user.
	open func() (channel.Channel, error)
	ch   channel.Channel
	// peers reports for each Tailscale host name whether it is online.
	peers func(ctx context.Context) (map[string]bool, error)
	// seen has the status of each session at the last tick, by id. A session
	// that is not in it counts as changed.
	seen map[string]session.Status
	// pending has the texts that wait for their parent, by the id of the
	// session they come from, oldest first.
	pending map[string][]*forward
	// away is the last away state that was printed. It is nil before the
	// first one.
	away *bool
}

// forward is a text from a session to its parent.
type forward struct {
	// id is the ID of the text in the registry. It is 0 when saving it there
	// failed.
	id int64
	// from is the session the text comes from, as it was when the text was
	// made.
	from registry.Session
	text string
	// marker goes into the Handled field of from once the text went out.
	marker string
	// failed is the last error that was printed for this text.
	failed string
	// retryAt is the earliest time to try the channel again after it failed.
	// A failed send can leave part of a long text sent, and a retry sends
	// that part again.
	retryAt time.Time
}

// channelRetry is how long a text waits after a failed send to the user.
const channelRetry = time.Minute

// newWatcher returns a watcher with the real Tailscale and nothing seen yet.
func newWatcher(a *app, log io.Writer, open func() (channel.Channel, error)) *watcher {
	return &watcher{a: a, log: log, open: open, peers: tailscalePeers, seen: map[string]session.Status{}, pending: map[string][]*forward{}}
}

// watch loads the texts that wait from the registry. For a session with no
// marker and no text that waits, it marks what the session shows now as
// passed on, so nothing old goes out. Then it runs a
// tick at once and one every interval, until ctx is cancelled. Then it
// returns nil. Only main and the operator can run it.
func (a *app) watch(ctx context.Context, every time.Duration, log io.Writer, open func() (channel.Channel, error)) error {
	if a.from.kind.StartsOnlyWorkers() {
		return fmt.Errorf("a %s can not run watch", a.from.kind)
	}
	w := newWatcher(a, log, open)
	if err := w.loadWaiting(ctx); err != nil {
		return err
	}
	w.markOld(ctx)
	for {
		w.tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

// tick looks at the sessions once. It works in these steps:
//
//  1. It asks Rex for the state of every live session, like ls does.
//  2. For each session whose state changed since the last tick, or that
//     reported the same state again, it reads the transcript when the
//     session is working or done. A message the user typed there makes the
//     user its driver. A session of kind main stays with the hub. When the
//     session is done, its last answer waits to go to its parent and the
//     Rex labels its CLI changed are put back, see keepLabels. An error
//     or a gone session gets one short line instead. Nothing waits for a
//     session of kind main, or for one the user drives. For a job session
//     only an answer with a QUESTION: line waits.
//  3. It sends the texts that wait, the oldest of each session first. The
//     parent of a session is the session that started it. When that one is
//     not live or the user drives it, the parent is the live session of kind
//     main. A parent that is not idle or done gets nothing yet, and a parent
//     gets one text per tick. A text for main ends with a line that says
//     whether the user is away, and so where a question for the user goes.
//     With no main at all the text goes to the user through the channel.
//     After a failed send there the text waits a minute.
//  4. It starts the waiting jobs, like "regent job tick" does.
//
// An answer is passed on once. The registry keeps a marker of the last
// one, so a new watcher does not send it again. It keeps the texts that wait
// too, so a new watcher still sends them.
func (w *watcher) tick(ctx context.Context) {
	live, err := w.a.store.List(ctx, false)
	if err != nil {
		w.logf("%v", err)
		return
	}
	fresh, err := w.a.refreshStates(ctx, live)
	if err != nil {
		w.logf("%v", err)
		return
	}
	listed := map[string]bool{}
	for i := range live {
		s, status := &live[i], fresh[i]
		listed[s.ID] = true
		if status == nil {
			continue
		}
		// Two turns that both end in done have two report times.
		if prev, known := w.seen[s.ID]; known && prev.State == status.State && prev.UpdatedAt.Equal(status.UpdatedAt) {
			continue
		}
		w.seen[s.ID] = *status
		w.changed(ctx, s)
	}
	// A gone session is not listed after the tick that saw it go.
	for id := range w.seen {
		if !listed[id] {
			delete(w.seen, id)
		}
	}

	w.deliver(ctx, live, w.isAway(ctx))

	jobs := *w.a
	jobs.out = w.log
	if _, err := jobs.startWaitingJobs(ctx); err != nil {
		w.logf("%v", err)
	}
}

// changed handles a session whose state changed. It can update s.
func (w *watcher) changed(ctx context.Context, s *registry.Session) {
	switch s.State {
	case session.StateWorking, session.StateDone:
		answer, err := w.a.lastAnswer(ctx, *s)
		if err != nil && !errors.Is(err, session.ErrNoAnswer) {
			w.logf("read %s: %v", s.ID, err)
			// The next tick reads it again.
			delete(w.seen, s.ID)
			return
		}
		w.userInput(ctx, s, answer.Prompts)
		if s.State == session.StateDone {
			w.keepLabels(ctx, *s)
		}
		if s.State == session.StateDone && answer.Text != "" {
			w.queue(ctx, s, answer.Text, answerMarker(answer))
		}
	case session.StateError:
		w.queue(ctx, s, fmt.Sprintf("Session %s reported an error. Look at it in Rex.", s.ID), "error")
	case session.StateGone:
		w.queue(ctx, s, fmt.Sprintf("Session %s is gone. Its Rex block no longer exists.", s.ID), "gone")
	}
}

// userInput looks for a message the user typed into s after the last one
// that was saved. It saves the time of the newest one and makes the user
// the driver of s, unless s is of kind main.
func (w *watcher) userInput(ctx context.Context, s *registry.Session, prompts []session.Prompt) {
	var newest time.Time
	for _, p := range prompts {
		// The registry keeps milliseconds.
		at := p.At.Truncate(time.Millisecond)
		if at.After(s.LastInput) && at.After(newest) && typedByUser(p.Text) {
			newest = at
		}
	}
	if newest.IsZero() {
		return
	}
	if err := w.a.store.SetLastInput(ctx, s.ID, newest); err != nil {
		w.logf("%v", err)
		return
	}
	s.LastInput = newest
	if s.Kind == registry.KindMain || s.Driver == registry.DriverUser {
		return
	}
	if err := w.a.store.SetDriver(ctx, s.ID, registry.DriverUser); err != nil {
		w.logf("%v", err)
		return
	}
	s.Driver = registry.DriverUser
	if err := w.a.store.DropWaitingTexts(ctx, s.ID); err != nil {
		w.logf("%v", err)
	}
	delete(w.pending, s.ID)
	w.logf("%s: the user typed in it, so regent stops driving it", s.ID)
}

// typedByUser reports whether a prompt was typed by the user. A prompt with
// a sender tag came through regent. So did a /goal, which start types with
// no tag.
func typedByUser(text string) bool {
	return !tagRE.MatchString(text) && !strings.HasPrefix(text, "/goal ")
}

// queue makes text wait for the parent of s, unless the marker says it went
// out already. Nothing waits for main or for a session the user drives. A
// job session only asks. Its text waits only when it has a QUESTION: line,
// and any other text gets its marker at once, so nobody reads it again.
func (w *watcher) queue(ctx context.Context, s *registry.Session, text, marker string) {
	if s.Kind == registry.KindMain || s.Driver == registry.DriverUser || s.Handled == marker ||
		slices.ContainsFunc(w.pending[s.ID], func(f *forward) bool { return f.marker == marker }) {
		return
	}
	if s.Kind == registry.KindJob && !questionRE.MatchString(text) {
		if err := w.a.store.SetHandled(ctx, s.ID, marker); err != nil {
			w.logf("%v", err)
			return
		}
		s.Handled = marker
		return
	}
	// A gone session is not listed again, so the text waits in memory even
	// when the registry fails.
	id, err := w.a.store.AddWaitingText(ctx, s.ID, text, marker)
	if err != nil {
		w.logf("%v", err)
	}
	w.pending[s.ID] = append(w.pending[s.ID], &forward{id: id, from: *s, text: text, marker: marker})
}

// loadWaiting adds the texts that wait in the registry, with each session as
// the registry has it now. It drops the texts of a session the user drives,
// as userInput does.
func (w *watcher) loadWaiting(ctx context.Context) error {
	texts, err := w.a.store.WaitingTexts(ctx)
	if err != nil {
		return err
	}
	for _, t := range texts {
		s, err := w.a.store.Get(ctx, t.SessionID)
		if err != nil {
			return err
		}
		if s.Driver == registry.DriverUser {
			if err := w.a.store.DropWaitingTexts(ctx, s.ID); err != nil {
				w.logf("%v", err)
			}
			continue
		}
		w.pending[s.ID] = append(w.pending[s.ID], &forward{id: t.ID, from: s, text: t.Text, marker: t.Marker})
	}
	return nil
}

// deliver sends the texts that wait, the oldest text of each session first.
// live has the states of this tick. A parent gets one text per tick, because
// it is busy once it has one.
func (w *watcher) deliver(ctx context.Context, live []registry.Session, away bool) {
	busy := map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(w.pending)) {
		f := w.pending[id][0]
		parent, found, skipped := parentOf(f.from, live)
		var err error
		to := "the user"
		switch {
		case found && (busy[parent.ID] || parent.State != session.StateIdle && parent.State != session.StateDone):
			continue
		case found:
			to = parent.ID
			text := f.text
			switch {
			case parent.Kind != registry.KindMain:
			case away:
				text += "\n\nThe user is away. A question for the user goes through regent notify."
			default:
				text += "\n\nThe user is at the computer. A question for the user goes in a QUESTION: line."
			}
			sender := *w.a
			// A line the user types in the parent holds the text until a later tick.
			sender.from, sender.out, sender.inputWait = senderFor(f.from), io.Discard, 0
			busy[parent.ID] = true
			err = sender.send(ctx, parent.ID, text)
			// The text may be in the line of the parent now. The user sends or clears it.
			if errors.Is(err, session.ErrTypedNotSent) {
				to, err = parent.ID+", typed but not sent", nil
			}
		case time.Now().Before(f.retryAt):
			continue
		default:
			if w.ch == nil {
				w.ch, err = w.open()
			}
			if err == nil {
				err = w.a.tell(ctx, w.ch, f.from.ID, f.text)
			}
			if err != nil {
				f.retryAt = time.Now().Add(channelRetry)
			}
		}
		switch {
		case err == nil && f.id != 0:
			err = w.a.store.WaitingTextSent(ctx, f.id)
		case err == nil:
			err = w.a.store.SetHandled(ctx, f.from.ID, f.marker)
		}
		if err != nil {
			if err.Error() != f.failed {
				w.logf("send %s to %s: %v", f.from.ID, to, err)
				f.failed = err.Error()
			}
			continue
		}
		if w.pending[id] = w.pending[id][1:]; len(w.pending[id]) == 0 {
			delete(w.pending, id)
		}
		if skipped != "" {
			to += ", because the user drives its parent " + skipped
		}
		w.logf("sent %s of %s to %s", strings.Split(f.marker, ":")[0], f.from.ID, to)
	}
}

// parentOf returns the live session that gets the texts of s. That is its
// parent, or the session of kind main when the parent is not live or the
// user drives it. It reports false when there is neither. skipped is the id
// of a parent that was passed over because the user drives it.
func parentOf(s registry.Session, live []registry.Session) (parent registry.Session, found bool, skipped string) {
	var main *registry.Session
	for i := range live {
		p := &live[i]
		switch {
		case !isLive(p.State) || p.ID == s.ID:
		case p.ID == s.ParentID && p.Driver == registry.DriverUser:
			skipped = p.ID
		case p.ID == s.ParentID:
			return *p, true, ""
		case p.Kind == registry.KindMain && main == nil:
			main = p
		}
	}
	if main == nil {
		return registry.Session{}, false, skipped
	}
	return *main, true, skipped
}

// isAway reports whether the user is away and prints a line when that
// changed. The user is away when the last message the user typed into any
// session is older than the quiet time of the config, or when every device
// of the config is offline in Tailscale. Before the user typed into any
// session only the devices count, and with no devices the user is away. A
// failed Tailscale call counts as online.
func (w *watcher) isAway(ctx context.Context) bool {
	all, err := w.a.store.List(ctx, true)
	if err != nil {
		w.logf("%v", err)
	}
	var last time.Time
	for _, s := range all {
		if s.LastInput.After(last) {
			last = s.LastInput
		}
	}
	away := time.Since(last) > w.a.cfg.Away.Quiet
	// With no input saved the quiet time says nothing, so Tailscale decides.
	if devices := w.a.cfg.Away.Devices; len(devices) > 0 && (!away || last.IsZero()) {
		away = false
		online, err := w.peers(ctx)
		if err != nil {
			w.logf("tailscale: %v", err)
		} else {
			away = !slices.ContainsFunc(devices, func(d string) bool { return online[d] })
		}
	}
	if w.away == nil || *w.away != away {
		w.away = &away
		if away {
			w.logf("the user is away")
		} else {
			w.logf("the user is at the computer")
		}
	}
	return away
}

// tailscalePeers runs "tailscale status --json" and returns whether each
// peer is online, by its host name.
func tailscalePeers(ctx context.Context) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tailscale", "status", "--json").Output()
	if err != nil {
		return nil, err
	}
	var status struct {
		Peer map[string]struct {
			HostName string
			Online   bool
		}
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return nil, err
	}
	online := map[string]bool{}
	for _, p := range status.Peer {
		online[p.HostName] = online[p.HostName] || p.Online
	}
	return online, nil
}

// answerMarker returns the marker of an answer. The same text can answer two
// prompts, like "ok", so the time of the last prompt is part of it.
func answerMarker(answer session.Answer) string {
	key := answer.Text
	if n := len(answer.Prompts); n > 0 {
		key = answer.Prompts[n-1].At.UTC().Format(time.RFC3339Nano) + " " + key
	}
	sum := sha256.Sum256([]byte(key))
	return "answer:" + hex.EncodeToString(sum[:8])
}

// markOld gives every live session that has no marker yet the marker of
// what it shows now, without sending anything. That is the marker of its
// last answer when it is done and the error marker when it is in error. So
// a first watch on a registry from before the watcher sends nothing old. A
// session with texts that wait is left alone, so what it did while no
// watcher ran goes out after them.
func (w *watcher) markOld(ctx context.Context) {
	live, err := w.a.store.List(ctx, false)
	if err == nil {
		_, err = w.a.refreshStates(ctx, live)
	}
	if err != nil {
		w.logf("%v", err)
		return
	}
	for _, s := range live {
		marker := ""
		switch {
		case s.Handled != "" || len(w.pending[s.ID]) > 0:
		case s.State == session.StateError:
			marker = "error"
		case s.State == session.StateDone:
			if answer, err := w.a.lastAnswer(ctx, s); err == nil {
				marker = answerMarker(answer)
			}
		}
		if marker == "" {
			continue
		}
		if err := w.a.store.SetHandled(ctx, s.ID, marker); err != nil {
			w.logf("%v", err)
		}
	}
}

// logf prints one line to the log of the watcher.
func (w *watcher) logf(format string, args ...any) {
	fmt.Fprintf(w.log, "regent: watch: "+format+"\n", args...)
}

// drive gives a session back to the hub, so regent drives it again. Only
// main and the operator can run it.
func (a *app) drive(ctx context.Context, id string) error {
	if a.from.kind.StartsOnlyWorkers() {
		return fmt.Errorf("a %s can not run drive", a.from.kind)
	}
	s, err := a.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := a.store.SetDriver(ctx, s.ID, registry.DriverHub); err != nil {
		return err
	}
	fmt.Fprintln(a.out, s.ID, "driven by", registry.DriverHub)
	return nil
}
