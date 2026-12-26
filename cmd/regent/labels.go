package main

import (
	"context"
	"slices"
	"strings"

	"github.com/mert574/regent/internal/registry"
)

// keepLabels puts back the Rex labels of s when its CLI renamed them. Rex's
// hook for agents tells Codex to rename its session, and that would undo the
// name regent gave it.
//
// A session in a tab renames the Rex session of the session that owns the
// tab, so that one gets its own label back. Nothing changes while the user
// drives s or that owner, or when the owner is main, because the user may
// have renamed it by hand. A record with no name is from before names and is
// left alone.
func (w *watcher) keepLabels(ctx context.Context, s registry.Session) {
	owner := s
	if s.RexWindow != "" {
		// Stopping the owner closes its tabs, so a live tab has a live owner.
		live, err := w.a.store.List(ctx, false)
		if err != nil {
			w.logf("%v", err)
			return
		}
		i := slices.IndexFunc(live, func(o registry.Session) bool {
			return o.RexWindow == "" && o.Host == s.Host && o.RexSession == s.RexSession
		})
		if i < 0 {
			return
		}
		owner = live[i]
	}
	if s.Name == "" || owner.Name == "" || owner.Kind == registry.KindMain || s.Driver == registry.DriverUser || owner.Driver == registry.DriverUser {
		return
	}
	var parent *registry.Session
	if owner.Kind == registry.KindWorker && owner.ParentID != "" {
		p, err := w.a.store.Get(ctx, owner.ParentID)
		if err != nil {
			w.logf("%v", err)
			return
		}
		parent = &p
	}
	host, err := w.a.cfg.Host(s.Host)
	if err != nil {
		w.logf("%v", err)
		return
	}
	label := sessionLabel(owner.Kind, owner.Name, owner.Host, parent)
	changed, err := w.a.ctl.KeepLabels(ctx, host.Server, s.RexSession, label, s.RexWindow, windowLabel(s.Kind, s.Name))
	if len(changed) > 0 {
		w.logf("%s: put the Rex label back, %s", s.ID, strings.Join(changed, ", "))
	}
	if err != nil {
		w.logf("labels of %s: %v", s.ID, err)
	}
}
