package daemonmode

import (
	"sync"
	"testing"
	"time"
)

func TestLeaseExcludesWork(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	var g Gate
	if !g.Start() || g.Idle() || g.Reserve("roll") {
		t.Fatal("reserved while work was active")
	}
	g.Done()
	if !g.Idle() || !g.Reserve("roll") || g.Start() || g.Reserve("other") {
		t.Fatal("lease admitted competing work")
	}
	g.Release("other")
	if g.Start() {
		t.Fatal("wrong owner released lease")
	}
	g.Release("roll")
	if !g.Start() {
		t.Fatal("release did not restore admission")
	}
	g.Done()
	g.Reserve("abandoned")
	g.until = time.Now().Add(-time.Second)
	if !g.Start() {
		t.Fatal("abandoned lease did not expire")
	}
	g.Done()
}

func TestReserveRacesFirstAdmission(t *testing.T) {
	t.Setenv("RUN_AS_DAEMON", "true")
	for range 200 {
		var g Gate
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var admitted, reserved bool
		go func() { defer wg.Done(); <-start; admitted = g.Start() }()
		go func() { defer wg.Done(); <-start; reserved = g.Reserve("roll") }()
		close(start)
		wg.Wait()
		if admitted == reserved {
			t.Fatalf("admitted=%v reserved=%v", admitted, reserved)
		}
	}
}
