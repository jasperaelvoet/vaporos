// Package daemon is vosd: it wires every service to the HTTP server and
// runs them until SIGTERM. In live mode it is the web installer.
package daemon

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/api"
	"github.com/jasperaelvoet/vaporos/internal/boot"
	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/display"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
	"github.com/jasperaelvoet/vaporos/internal/install"
	"github.com/jasperaelvoet/vaporos/internal/power"
	"github.com/jasperaelvoet/vaporos/internal/storage"
	"github.com/jasperaelvoet/vaporos/internal/sunshine"
	"github.com/jasperaelvoet/vaporos/internal/system"
	"github.com/jasperaelvoet/vaporos/internal/update"
	"github.com/jasperaelvoet/vaporos/internal/userapps"
	"github.com/jasperaelvoet/vaporos/internal/web"
)

func Main(args []string) int {
	log.SetFlags(0)
	cfg, err := config.Load()
	if err != nil {
		log.Printf("config: %v (using defaults)", err)
	}
	live := config.IsLive()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	version := system.Version()
	listening := make(chan net.Addr, 1)
	srv := api.New(api.Options{
		Addr:      fmt.Sprintf(":%d", config.HTTPPort),
		Installer: live,
		Version:   version,
		Ready:     func(a net.Addr) { listening <- a },
	})
	srv.SetSetupCode(setupCode(live))
	if live {
		// A PC with no monitor could never show the code, so the installer
		// waives it until one is plugged in (the api ignores this outside
		// installer mode).
		srv.SetSetupWaiver(headless)
	}
	// web.allow_public is read from config.json as requests arrive, so a
	// hand edit applies without restarting vosd.
	srv.SetAllowPublic(newConfigWatch().allowPublic)
	web.Register(srv)

	disp := display.NewManager(cfg)
	disp.SetSetupCode(srv.SetupCode())
	disp.Routes(srv)
	sys := system.NewService(cfg)
	sys.Routes(srv)

	ann := newAnnouncer(live, version, func() string { return announcedCode(srv) })
	srv.OnSetupCodeChange(func(code string) {
		// First-run setup finished: the welcome screen, the serial line
		// and the next vosd start all stop offering the code.
		disp.SetSetupCode(code)
		if code == "" {
			forgetSetupCode()
		}
		ann.poke()
	})

	runners := []runner{{"display", disp.Run}}
	if live {
		install.NewService(cfg).Routes(srv)
	} else {
		up := update.NewService(cfg)
		sun := sunshine.NewService(cfg)
		sto := storage.NewService(cfg)
		ext := extensions.NewService(cfg)
		// Steam restarts so `vos steam prepare` applies what changed under it,
		// which includes whether the other slot can start games through
		// `vos ext launch`; a person's change in Apps asks as theirs.
		ext.SetSteamRestarter(disp.RestartSteam)
		ext.SetSteamPromoter(disp.PromoteSteam)
		// Apps' tiles are in steam.json from each app's record on; a
		// person's change in Apps rewrites it, and Restart Steam acts at once.
		apps := userapps.NewService(cfg)
		ext.SetUserShortcuts(apps.SteamShortcuts)
		apps.SetSteam(ext.SyncSteamFor, disp.RestartSteamNow, func() bool {
			on, _ := disp.Streaming()
			return on
		})
		// Interface scaling learns from Sunshine's side what only it sees:
		// a resumed stream, and the device that pairs.
		sun.SetScreens(disp)
		up.SetSlotsChanged(ext.SlotsChanged)
		// The display's session only counts while Sunshine agrees a client is
		// (or may soon be) connected: a stream abandoned without quitting,
		// whose app Sunshine could not close, must not keep the PC awake.
		streaming := func() (bool, string) {
			if on, _ := sun.Busy(); !on {
				return false, ""
			}
			return disp.Streaming()
		}
		// A stream only counts while someone is at it: a client left
		// connected to Steam's home screen must not keep the PC awake.
		input := power.NewInputWatch()
		pow := power.NewService(cfg, input.Attended(streaming), input.Attended(sun.Busy), up.Busy, ext.Busy, apps.Busy)
		// Someone using the web UI keeps the machine from idling off.
		srv.OnActivity(pow.Touch)
		wireAutoRestart(ext, sys.Reboot, up.View, pow.OnTick)
		// Every restart and power off of vosd's own first takes out what
		// VaporOS set in Steam when the next start goes back to a VaporOS
		// built before extensions, holding the display's units meanwhile.
		ext.SetDisplayHold(disp.HoldUnits)
		sys.SetGoingDown(ext.GoingDown)
		up.SetGoingDown(ext.GoingDown)
		pow.SetGoingDown(ext.GoingDown)
		for _, r := range []interface{ Routes(*api.Server) }{up, sun, sto, pow, ext, apps} {
			r.Routes(srv)
		}
		srv.Handle("GET", "/status", api.Authed, statusSources{
			system: sys.Info, sunshine: sun.Summary, stream: disp.CurrentSession,
			display: disp.Info, update: up.View, power: pow.Summary, extensions: ext.RestartNeeded,
		}.handle)
		runners = append(runners,
			runner{"update", up.Run},
			runner{"sunshine", sun.Run},
			runner{"storage", sto.Run},
			runner{"extensions", ext.Run},
			runner{"extensions-steam", ext.WatchSteam},
			runner{"apps", apps.Run},
			runner{"power", pow.Run},
			runner{"system", sys.Run})
		// The session socket (vos session begin|end) is served by disp.Run.
	}
	var wg sync.WaitGroup
	for _, r := range runners {
		wg.Add(1)
		go func() {
			defer wg.Done()
			supervise(ctx, r)
		}()
	}
	go func() {
		select {
		case a := <-listening:
			mode := "os"
			if live {
				mode = "installer"
			}
			log.Printf("vosd %s (%s) listening on %s", version, mode, a)
		case <-ctx.Done():
			return
		}
		if err := sdNotify("READY=1"); err != nil {
			log.Printf("sd_notify: %v", err)
		}
		ann.run(ctx)
	}()

	err = srv.Run(ctx)
	_ = sdNotify("STOPPING=1")
	stop() // a listen error must stop the services too
	waitTimeout(&wg, stopTimeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vosd:", err)
		return 1
	}
	return 0
}

// autoRestarter is the extensions' side of the auto-restart.
type autoRestarter interface {
	SetAutoRestart(reboot func(ctx context.Context, message string) (bool, error), nextBoot func() extensions.NextBoot)
	IdleTick(ctx context.Context, t extensions.IdleTick)
}

// wireAutoRestart lets the extensions restart the PC by themselves once it
// is idle (docs/CONTRACTS.md "Extensions"): they decide in the idle
// policy's pass (onTick, power.Service.OnTick) and restart through the
// system service's guard (reboot, system.Service.Reboot), saying which
// VaporOS starts first when the update service's view has a staged update
// or rollback.
func wireAutoRestart(ext autoRestarter, reboot func(context.Context, string) (bool, error),
	view func() update.View, onTick func(func(context.Context, power.Tick))) {
	ext.SetAutoRestart(reboot, func() extensions.NextBoot { return nextBootOf(view()) })
	onTick(func(ctx context.Context, t power.Tick) {
		ext.IdleTick(ctx, extensions.IdleTick{Idle: t.Idle, ShutdownIn: t.ShutdownIn, PoweringOff: t.PoweringOff})
	})
}

// nextBootOf is the VaporOS a restart starts instead of the running one:
// newer is an update, anything else a rollback (as restartFor says).
func nextBootOf(v update.View) extensions.NextBoot {
	if v.NextBoot == nil || v.NextBoot.Version == "" {
		return extensions.NextBoot{}
	}
	return extensions.NextBoot{Version: v.NextBoot.Version,
		Rollback: boot.CompareVersions(v.NextBoot.Version, v.Booted) <= 0}
}

// stopTimeout bounds how long vosd waits for services to wind down (drop
// DRM master, close sockets) after SIGTERM; systemd allows 90 s.
const stopTimeout = 10 * time.Second

// firstRestartDelay is the wait before restarting a service that panicked;
// it doubles per panic up to a minute. A variable for tests.
var firstRestartDelay = time.Second

// runner is one long-lived service loop.
type runner struct {
	name string
	run  func(context.Context)
}

// supervise runs r until ctx ends. A panic is logged and the service is
// restarted with backoff instead of taking vosd down: the web UI must stay
// up, since it is how a broken image gets updated or rolled back. A Run
// that returns normally is done and is not restarted.
func supervise(ctx context.Context, r runner) {
	backoff := firstRestartDelay
	for {
		if !runRecovered(ctx, r) || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, time.Minute)
	}
}

// runRecovered runs r once and reports whether it panicked.
func runRecovered(ctx context.Context, r runner) (panicked bool) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("%s: panic: %v\n%s", r.name, p, debug.Stack())
			panicked = true
		}
	}()
	r.run(ctx)
	return false
}

// waitTimeout waits for wg, giving up after d.
func waitTimeout(wg *sync.WaitGroup, d time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
		log.Printf("vosd: services still stopping after %v; exiting anyway", d)
	}
}
