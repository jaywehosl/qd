package qdmobile

import (
	"context"
	"time"

	"github.com/jaywehosl/qd/internal/clientrun"
	"github.com/jaywehosl/qd/internal/qcli"
)

type pathCheck struct {
	live       *qcli.Tunnel
	tag, under string
	ctx        context.Context
	cancel     context.CancelFunc
}

func (c *Client) nextCheckLocked() *pathCheck {
	if c.pathCheck != nil {
		c.pathCheck.cancel()
		c.pathCheck = nil
	}
	if c.running && c.live != nil {
		ctx, cancel := context.WithCancel(context.Background())
		c.pathCheck = &pathCheck{live: c.live, tag: c.netTag, under: c.pathTag, ctx: ctx, cancel: cancel}
	}
	return c.pathCheck
}

func (p *pathCheck) wait(delay time.Duration) bool {
	select {
	case <-p.ctx.Done():
		return false
	case <-time.After(delay):
		return p.ctx.Err() == nil
	}
}

func (c *Client) watch(ctx context.Context, stop <-chan struct{}, live *qcli.Tunnel) {
	clientrun.Watch{
		Live: live,
		Migrate: func(ctx context.Context) bool {
			c.mu.Lock()
			check := c.pathCheck
			c.mu.Unlock()
			if check != nil && check.live == live && ctx.Err() == nil {
				c.move(check)
			}
			return true
		},
		Lost: func(why error) {
			say("roam: %v, coming back", why)
			go c.lost(live, nil)
		},
		Say: say,
	}.Run(ctx, stop)
}

func (c *Client) move(check *pathCheck) {
	c.migrateMu.Lock()
	defer c.migrateMu.Unlock()
	c.mu.Lock()
	if c.pathCheck != check || check.ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	c.pathTag = ""
	c.mu.Unlock()

	live := check.live
	if !clientrun.Move(check.ctx, live, say) {
		if check.ctx.Err() == nil {
			go c.lost(live, check)
		}
		return
	}

	c.mu.Lock()
	if c.pathCheck != check {
		c.mu.Unlock()
		return
	}
	c.pathTag = check.tag
	proof := c.nextCheckLocked()
	talk := c.talk
	c.mu.Unlock()
	if talk != nil {
		talk.Reset()
	}
	go func() {
		held := func() bool { return proof.ctx.Err() == nil }
		if !clientrun.Prove(live, held, say) && held() {
			c.lost(live, proof)
		}
	}()
}
