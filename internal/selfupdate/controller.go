package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
)

// ErrDisabled is wrapped by Trigger when auto-update is off for this run.
var ErrDisabled = errors.New("auto-update is disabled")

// Controller owns the Agent's auto-update state and its single check loop.
// The periodic ticker and Trigger share that loop, so at most one check runs
// at a time.
type Controller struct {
	mu             sync.Mutex
	status         proto.UpdateStatus
	disabledReason string // non-empty only for a disabled controller
	busy           bool   // a check is running or queued
	changes        chan struct{}
	trigger        chan struct{}
	now            func() time.Time
}

func newController(now func() time.Time) *Controller {
	return &Controller{
		status:  proto.UpdateStatus{State: proto.UpdateStateUnknown},
		changes: make(chan struct{}, 1),
		trigger: make(chan struct{}, 1),
		now:     now,
	}
}

func newDisabledController(reason string) *Controller {
	c := newController(time.Now)
	c.status = proto.UpdateStatus{State: proto.UpdateStateDisabled}
	c.disabledReason = reason
	return c
}

// Status returns a snapshot of the current update state.
func (c *Controller) Status() proto.UpdateStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Changes is signaled after every state change. The signal is coalesced and
// may be stale, so receivers re-read Status.
func (c *Controller) Changes() <-chan struct{} { return c.changes }

// DisabledReason is why auto-update is off for this run, or "" when it is on.
func (c *Controller) DisabledReason() string { return c.disabledReason }

// Trigger asks for an immediate update check. It reports started=false, with
// no error, when a check is already running or queued; that check's outcome
// shows up in Status either way. A disabled controller returns ErrDisabled.
func (c *Controller) Trigger() (started bool, err error) {
	if c.disabledReason != "" {
		return false, fmt.Errorf("%w: %s", ErrDisabled, c.disabledReason)
	}
	if !c.claim() {
		log.Print("selfupdate: update check requested while one is already running or queued")
		return false, nil
	}
	log.Print("selfupdate: update check requested")
	c.trigger <- struct{}{}
	return true, nil
}

// claim marks a check as running or queued, and reports false when one
// already is.
func (c *Controller) claim() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busy {
		return false
	}
	c.busy = true
	return true
}

func (c *Controller) release() {
	c.mu.Lock()
	c.busy = false
	c.mu.Unlock()
}

// update applies mutate to the status, sanitizes it, logs a state transition
// and signals Changes.
func (c *Controller) update(mutate func(s *proto.UpdateStatus)) {
	c.mu.Lock()
	prev := c.status.State
	next := c.status
	mutate(&next)
	c.status = next.Sanitized()
	cur := c.status
	c.mu.Unlock()

	if cur.State != prev {
		log.Printf("selfupdate: state %s -> %s (latest=%q error=%q)", prev, cur.State, cur.LatestVersion, cur.LastError)
	}
	select {
	case c.changes <- struct{}{}:
	default:
	}
}

// check runs one update check and records its outcome. It reports whether an
// update was installed: the process is then about to be replaced (Windows
// stops the service shortly after), so no further check may start.
func (c *Controller) check(ctx context.Context, client *http.Client, apiURL, currentVersion string) (installed bool) {
	found := false
	latest, err := checkOnce(ctx, client, apiURL, currentVersion, func(latest string) {
		found = true
		c.update(func(s *proto.UpdateStatus) {
			s.State = proto.UpdateStatePending
			s.LatestVersion = latest
			s.LastCheckedAt = c.now().UTC().Format(time.RFC3339)
			s.LastError = ""
		})
	})
	switch {
	case err != nil:
		log.Printf("selfupdate: check failed: %v", err)
		c.update(func(s *proto.UpdateStatus) {
			s.State = proto.UpdateStateFailed
			s.LastCheckedAt = c.now().UTC().Format(time.RFC3339)
			s.LastError = err.Error()
		})
	case !found:
		c.update(func(s *proto.UpdateStatus) {
			s.State = proto.UpdateStateUpToDate
			s.LatestVersion = latest
			s.LastCheckedAt = c.now().UTC().Format(time.RFC3339)
			s.LastError = ""
		})
	}
	return found && err == nil
}

// run is the single check loop. The first check runs immediately; busy was
// already claimed by Start for it. After an install busy stays set for good.
func (c *Controller) run(ctx context.Context, client *http.Client, apiURL, currentVersion string, interval time.Duration) {
	runCheck := func() {
		if !c.check(ctx, client, apiURL, currentVersion) {
			c.release()
		}
	}
	runCheck()

	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c.claim() {
				runCheck()
			}
		case <-c.trigger:
			runCheck()
		}
	}
}
