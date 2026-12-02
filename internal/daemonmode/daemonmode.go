// Package daemonmode isolates the policy and work-admission gate of a chat daemon.
package daemonmode

import (
	"os"
	"sync"
	"time"
)

func Enabled() bool { return os.Getenv("RUN_AS_DAEMON") == "true" }

// The lease expires if the control plane dies after reserving the daemon.
// A normal redeploy tears down the old pod well before expiry.
const LeaseDuration = 5 * time.Minute

type Gate struct {
	mu    sync.Mutex
	work  int
	token string
	until time.Time
}

var Process Gate

// Start reserves work across handoffs between a queue, a flow and an agent turn.
func (g *Gate) Start() bool {
	if !Enabled() {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Now().Before(g.until) {
		return false
	}
	g.work++
	return true
}
func (g *Gate) Done() {
	if !Enabled() {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.work--
}
func (g *Gate) Idle() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.work == 0 && !time.Now().Before(g.until)
}

// Reserve excludes new work only when there is no active or queued work.
func (g *Gate) Reserve(token string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if token == "" || g.work != 0 || (time.Now().Before(g.until) && g.token != token) {
		return false
	}
	g.token = token
	g.until = time.Now().Add(LeaseDuration)
	return true
}

func (g *Gate) Release(token string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if token != "" && g.token == token {
		g.token = ""
		g.until = time.Time{}
	}
}
