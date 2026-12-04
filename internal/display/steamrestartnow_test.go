package display

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jasperaelvoet/vaporos/internal/session"
)

// A person's Restart Steam is refused while a game runs, and asks nothing
// when there is no Steam to restart.
func TestRestartSteamNowRefuses(t *testing.T) {
	ctx := context.Background()
	m, h, _ := gamingBox(t, false)
	h.mu.Lock()
	h.game = true
	h.mu.Unlock()
	if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); ok || !errors.Is(err, ErrGameRunning) || pending(m) != nil {
		t.Fatalf("a game runs: %v, %v, pending %+v", ok, err, pending(m))
	}
	h.mu.Lock()
	h.game = false
	h.mu.Unlock()
	for _, state := range []string{"inactive", "failed", "deactivating"} {
		h.mu.Lock()
		h.states = map[string]string{unitKey(GamescopeUnit, true): state}
		h.mu.Unlock()
		if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); ok || err != nil || pending(m) != nil {
			t.Fatalf("gamescope %s: %v, %v, pending %+v", state, ok, err, pending(m))
		}
	}
	h.mu.Lock()
	h.states = map[string]string{unitKey(GamescopeUnit, true): "activating"}
	h.mu.Unlock()
	if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); !ok || err != nil || pending(m) == nil || !pending(m).now {
		t.Fatalf("gamescope starting: %v, %v, pending %+v", ok, err, pending(m))
	}

	// On the welcome screen gamescope is down: its next start runs prepare.
	m, _, _ = gamingBox(t, false)
	m.mu.Lock()
	m.state = StateWelcome
	m.mu.Unlock()
	if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); ok || err != nil || pending(m) != nil {
		t.Fatalf("welcome: %v, %v", ok, err)
	}
}

// It acts during a session and with a monitor, whatever a download or a
// Sunshine client says, where vosd's own requests wait or are dropped.
func TestRestartSteamNowDuringASession(t *testing.T) {
	ctx := context.Background()
	for _, monitor := range []bool{false, true} {
		m, h, _ := gamingBox(t, monitor)
		m.Begin(ctx, session.Request{Client: "Deck", Width: 1280, Height: 800, FPS: 90})
		h.mu.Lock()
		h.steamExits = true
		h.busy = "streaming to Deck"
		pid := h.steamPID
		h.mu.Unlock()
		h.resetCalls()
		if out, _ := m.restartSteam(ctx, request(m, "extensions changed", true)); out == steamRestarted || len(steamCalls(h)) != 0 {
			t.Fatalf("monitor %v: a person's app change acted during a session: %v, %q", monitor, out, steamCalls(h))
		}
		if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); !ok || err != nil {
			t.Fatalf("monitor %v: %v, %v", monitor, ok, err)
		}
		out, err := m.restartSteam(ctx, pending(m))
		if err != nil || out != steamRestarted {
			t.Fatalf("monitor %v: outcome %v, %v", monitor, out, err)
		}
		if got := steamCalls(h); len(got) != 1 || got[0] != "steam -shutdown "+strconv.Itoa(pid) {
			t.Fatalf("monitor %v: calls %q", monitor, got)
		}
	}

	// Without a session, a monitor drops vosd's own request but not this one.
	m, h, _ := gamingBox(t, true)
	h.mu.Lock()
	h.steamExits = true
	h.mu.Unlock()
	if out, _ := m.restartSteam(ctx, request(m, "x", true)); out != steamNotNeeded {
		t.Fatalf("vosd's request with a monitor: %v", out)
	}
	m.RestartSteamNow(ctx, "Restart Steam")
	if out, _ := m.restartSteam(ctx, pending(m)); out != steamRestarted {
		t.Fatalf("with a monitor: %v", out)
	}
}

// A game that starts after the request holds it back, and makes it an
// ordinary person's request: it never fires in the middle of a later
// session, and waits for nothing busy.
func TestRestartSteamNowWaitsForAGame(t *testing.T) {
	ctx := context.Background()
	m, h, _ := gamingBox(t, false)
	h.steamExits = true
	if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	h.mu.Lock()
	h.game, h.busy = true, "a Steam game is running"
	h.mu.Unlock()
	m.maybeRestartSteam(ctx)
	waitSteam(t, m)
	if len(steamCalls(h)) != 0 || pending(m) == nil {
		t.Fatalf("restarted under a game: %q", steamCalls(h))
	}
	if r := pending(m); r == nil || r.now || !r.user {
		t.Fatalf("held back by a game %+v", r)
	}
	// A vosd request that comes meanwhile stays the person's.
	m.RestartSteam("extensions changed", false)
	if r := pending(m); r == nil || r.now || !r.user {
		t.Fatalf("merged %+v", r)
	}
	h.mu.Lock()
	h.game, h.busy = false, "Steam is downloading"
	h.mu.Unlock()
	m.maybeRestartSteam(ctx)
	waitSteam(t, m)
	if got := steamCalls(h); len(got) != 0 || pending(m) == nil {
		t.Fatalf("restarted while busy: %q, pending %+v", got, pending(m))
	}
	h.mu.Lock()
	h.busy = ""
	h.mu.Unlock()
	m.maybeRestartSteam(ctx)
	waitSteam(t, m)
	if got := steamCalls(h); len(got) != 1 || pending(m) != nil {
		t.Fatalf("not restarted once quiet: %q, pending %+v", got, pending(m))
	}
}

// During a session the Sunshine service hears that gamescope goes away on
// purpose (steam.restarting), and that it is back (steam.restarted).
func TestRestartSteamNowTellsSunshine(t *testing.T) {
	ctx := context.Background()
	m, h, _ := gamingBox(t, false)
	evs, unsubscribe := m.hub.Subscribe()
	defer unsubscribe()
	m.Begin(ctx, session.Request{Client: "Phone", Width: 1280, Height: 720, FPS: 60})
	h.mu.Lock()
	h.steamExits = true
	h.mu.Unlock()
	if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	m.maybeRestartSteam(ctx)
	waitSteam(t, m)
	var topics []string
	for len(evs) > 0 {
		ev := <-evs
		if strings.HasPrefix(ev.Topic, "steam.") {
			topics = append(topics, ev.Topic)
		}
	}
	if !slices.Equal(topics, []string{"steam.restarting", "steam.restarted"}) {
		t.Fatalf("topics %q", topics)
	}
}

// During a session the gamescope that comes back gets the session's mode,
// HDR and composition again, as Begin gave the one before.
func TestRestartSteamNowReappliesTheSession(t *testing.T) {
	ctx := context.Background()
	m, h, _ := gamingBox(t, false)
	if r := m.Begin(ctx, session.Request{Client: "TV", Width: 3840, Height: 2160, FPS: 60, HDR: true}); !r.OK || !r.HDR {
		t.Fatalf("begin %+v", r)
	}
	gate, started := make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.steamExits = true
	h.shutdownGate, h.shutdownStarted = gate, started
	h.mu.Unlock()
	if ok, err := m.RestartSteamNow(ctx, "Restart Steam"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	m.maybeRestartSteam(ctx)
	<-started
	// The new gamescope comes up in another mode than the session's.
	if err := os.WriteFile(ModesCfgPath(), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	close(gate)
	waitSteam(t, m)
	h.mu.Lock()
	scan := h.scan
	h.mu.Unlock()
	if scan.String() != "3840x2160@60" {
		t.Fatalf("scanning %s", scan)
	}
	if on, prop := h.hdrState(); !on || prop != "1" {
		t.Errorf("hdr = %v, property %q", on, prop)
	}
	if on, prop := h.compositeState(); !on || prop != "1" {
		t.Errorf("composite = %v, property %q", on, prop)
	}
	if !slices.Contains(h.callLog(), "gamescopectl backend_set_dirty") {
		t.Errorf("no nudge: %q", h.callLog())
	}
	if pending(m) != nil {
		t.Fatalf("still pending: %+v", pending(m))
	}
}
