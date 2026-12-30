package qdmobile

import (
	"strings"
	"sync/atomic"
	"time"

	"github.com/jaywehosl/qd/internal/clientrun"
	"github.com/jaywehosl/qd/internal/pace"
	"github.com/jaywehosl/qd/internal/roads"
)

const (
	settle     = 250 * time.Millisecond
	lingerFor  = 30 * time.Second
	lingerStep = 5 * time.Second
	glanceWait = pace.GlanceWait
)

var (
	relinking atomic.Bool
	again     atomic.Bool
)

func (c *Client) NetworkChanged(tag string) {
	c.setNetwork(tag, false)
}

func (c *Client) NetworkUpdated(tag string) {
	c.setNetwork(tag, true)
}

func (c *Client) setNetwork(tag string, update bool) {
	c.mu.Lock()
	same := tag == c.netTag
	if tag == "" || (update && !same) || (!update && same) {
		c.mu.Unlock()
		return
	}
	c.netTag = tag
	check := c.nextCheckLocked()
	dns := c.dns
	c.mu.Unlock()

	say("net: tag=%s linkUpdate=%v running=%v", tag, update, check != nil)
	roads.Forget()
	if dns != nil {
		dns.Flush()
	}
	if check != nil {
		go c.follow(check)
	} else if c.wanted.Load() {
		select {
		case nudge <- struct{}{}:
		default:
		}
	}
}

func (c *Client) follow(check *pathCheck) {
	if !check.wait(settle) {
		return
	}
	live, ctx := check.live, check.ctx
	answers := func() bool {
		return ctx.Err() == nil && clientrun.PathAnswers(ctx, live, glanceWait, say)
	}
	if check.tag == check.under {
		if answers() {
			if ctx.Err() == nil {
				live.Reseek()
			}
			return
		}
	} else if check.under != "" && live.CanMigrate() && live.Reaches(ctx) && answers() {
		say("net: the path in use still answers, staying on it")
		for waited := time.Duration(0); waited < lingerFor; waited += lingerStep {
			if !check.wait(lingerStep) {
				return
			}
			if !answers() {
				break
			}
		}
	}
	c.move(check)
}

func (c *Client) NetworkLost(id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	best := strings.HasSuffix(c.netTag, ":"+id)
	under := strings.HasSuffix(c.pathTag, ":"+id)
	if !best && !under {
		c.mu.Unlock()
		return
	}
	if best {
		c.netTag = ""
	}
	if under {
		c.pathTag = ""
	}
	check := c.nextCheckLocked()
	c.mu.Unlock()
	roads.Forget()
	say("net: lost %s best=%v under=%v", id, best, under)
	if check != nil && check.tag != "" {
		go c.move(check)
	}
}

func (c *Client) relink() {
	if !relinking.CompareAndSwap(false, true) {
		again.Store(true)
		return
	}
	defer relinking.Store(false)

	for {
		again.Store(false)

		if !c.Running() {
			return
		}

		c.stopCarry()
		if err := c.api.Reconnect(); err != nil {
			say("relink: could not come back: %v", err)
			go c.comeBack()
		}

		if !again.Load() {
			return
		}
	}
}
