package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/mert574/regent/internal/registry"
)

// orchestrator makes sure the orchestrator chat runs. When a live session of
// kind main exists, it prints its id and does nothing else. Otherwise it
// starts one with the settings of the [orchestrator] table and prints what
// start prints.
//
// The states come from Rex first, so a chat that ended does not count. A
// chat whose host gives no answer keeps its saved state and counts as live.
//
// Only main and the operator can run it.
func (a *app) orchestrator(ctx context.Context) error {
	if a.from.kind == registry.KindLead || a.from.kind == registry.KindWorker {
		return fmt.Errorf("a %s can not run orchestrator", a.from.kind)
	}
	live, err := a.store.List(ctx, false)
	if err != nil {
		return err
	}
	if _, err := a.refreshStates(ctx, live); err != nil {
		return err
	}
	for _, s := range live {
		if s.Kind == registry.KindMain && isLive(s.State) {
			fmt.Fprintln(a.out, s.ID)
			return nil
		}
	}

	o := a.cfg.Orchestrator
	if o.Provider == "" {
		return errors.New("the config has no provider in [orchestrator]")
	}
	brief := ""
	if o.Prompt != "" {
		if brief, err = a.prompt(o.Prompt); err != nil {
			return err
		}
	}
	_, err = a.start(ctx, startOptions{
		host:     o.Host,
		provider: o.Provider,
		folder:   o.Folder,
		kind:     string(registry.KindMain),
		model:    o.Model,
		brief:    brief,
	})
	return err
}
