package userapps

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/events"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gameproc"
	"github.com/jasperaelvoet/vaporos/internal/sysd"
)

// Service is vosd's side of Apps (docs/CONTRACTS.md "Apps"): apps.json,
// the uploads, the `vos apps` jobs it runs as vapor, the end-of-install
// watch, removal and the trash, the /apps routes and apps.state.
type Service struct {
	cfg *config.Config

	mu       sync.Mutex // apps.json's every load, change and save, and the fields below
	rec      *Record    // apps.json as last read or written, nil before
	recErr   error      // why it could not be read
	recKey   string     // its stat when read
	states   map[string]*appState
	jobs     int       // vos apps commands running: busy
	chunkAt  time.Time // the last chunk: busy for busyAfterChunk
	tellAt   time.Time // the last chunk that published apps.state
	lastDoc  []byte    // apps.state as last published
	drives   string    // the connected drives the last sweep saw
	sweeping bool
	purging  map[string]bool // trash folders being purged

	dirty  chan struct{}
	base   context.Context // background jobs end with it
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// Seams; NewService wires the real ones.
	now         func() time.Time
	uid, gid    int
	run         func(ctx context.Context, args []string, progress func(line []byte)) ([]byte, error)
	mounts      func() ([]gamedrive.Mount, error)
	judge       func(ms []gamedrive.Mount, disk string) (uuid, reason string)
	free        func(dir string) (uint64, error)
	runningApps func() []uint64
	gameRunning func() bool
	publish     func(topic string, data any)
	steamIDs    func() map[uint32]bool
	launch      func(ctx context.Context, url string) error
	syncSteam   func(reason string, user bool) (bool, error)
	restartNow  func(ctx context.Context, reason string) (bool, error)
	streaming   func() bool
}

// appState is what vosd keeps of an app beside apps.json.
type appState struct {
	op       string     // the change under way ("" none): another is busy
	up       sync.Mutex // one chunk at a time
	received []int64    // per file while receiving; nil until read from the drive
	// addReceived is the same for the setup being added (Adding).
	addReceived []int64
	// fetchErr is why the download of a ready-made setup failed ("" when
	// it did not): kept until it is tried again or cancelled.
	fetchErr string
	job      *Job
	tried    time.Time // the .vaporos/installing time the watch last scanned for
	triedAt  time.Time // when
	// A check of the files or a ready-made setup's download that runs:
	// stop ends it, done closes once it ended (a removal stops either, a
	// cancelled setup its download).
	stop context.CancelFunc
	done chan struct{}
}

// Job is an unpack, a check of the files or a scan under way (GET
// /apps, job).
type Job struct {
	Kind  string `json:"kind"`
	Bytes *int64 `json:"bytes,omitempty"`
	Total *int64 `json:"total,omitempty"`
}

// The vos apps commands' time limits, as vosd gives them.
const (
	scanLimit   = 60 * time.Second
	purgeLimit  = 30 * time.Minute
	launchLimit = 100 * time.Second
)

// unpackLimit is an unpack's time limit: 30 minutes and a minute for
// each started GB of the archive, at most 12 hours.
func unpackLimit(size int64) time.Duration {
	gb := (max(size, 0) + 1e9 - 1) / 1e9
	return min(30*time.Minute+time.Duration(gb)*time.Minute, 12*time.Hour)
}

// Timing of the watch, the event and idle shutdown's busy.
var (
	tickEvery      = 5 * time.Second
	gcEvery        = time.Hour
	publishGap     = 250 * time.Millisecond
	progressGap    = time.Second
	busyAfterChunk = 3 * time.Minute
	abandonAfter   = 7 * 24 * time.Hour
	installGrace   = 10 * time.Second
	rescanAfter    = 10 * time.Minute
)

// vosBinary is the vos the jobs run.
const vosBinary = "/usr/bin/vos"

// NewService is Apps' service. The daemon sets its Steam side (SetSteam)
// and registers its routes.
func NewService(cfg *config.Config) *Service {
	base, cancel := context.WithCancel(context.Background())
	probe := gameproc.Default()
	s := &Service{
		cfg: cfg, states: map[string]*appState{}, dirty: make(chan struct{}, 1),
		base: base, cancel: cancel,
		now: time.Now, uid: config.GamerUID, gid: config.GamerUID,
		run:         runVos,
		mounts:      gamedrive.ReadMounts,
		judge:       Judge,
		free:        gamedrive.Free,
		runningApps: probe.RunningApps,
		gameRunning: probe.GameRunning,
		publish:     events.Publish,
		steamIDs:    SteamAppIDs,
		launch: func(ctx context.Context, url string) error {
			_, err := sysd.AsGamer(ctx, vosBinary, "session", "launch", url)
			return err
		},
		syncSteam:  func(string, bool) (bool, error) { return false, nil },
		restartNow: func(context.Context, string) (bool, error) { return false, nil },
		streaming:  func() bool { return false },
	}
	return s
}

// SetSteam wires the Steam side: sync rewrites steam.json
// (extensions.Service.SyncSteamFor), restartNow is Restart Steam
// (display.Manager.RestartSteamNow) and streaming says a session runs.
// The extensions service lists the apps' tiles through SteamShortcuts.
func (s *Service) SetSteam(sync func(reason string, user bool) (bool, error),
	restartNow func(ctx context.Context, reason string) (bool, error), streaming func() bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncSteam, s.restartNow, s.streaming = sync, restartNow, streaming
}

// Run repairs an add cut short, sweeps the trash and leftovers, picks up
// an unpack cut short, and then watches install runs, abandoned uploads
// and the drives, publishing apps.state, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	go s.publisher(ctx)
	s.repair()
	s.sweep(true)
	s.collect()
	tick := time.NewTicker(tickEvery)
	defer tick.Stop()
	gc := time.NewTicker(gcEvery)
	defer gc.Stop()
	for {
		select {
		case <-ctx.Done():
			s.cancel()
			done := make(chan struct{})
			go func() { s.wg.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
			return
		case <-tick.C:
			s.watchInstalls()
			s.sweep(false)
			s.changed()
		case <-gc.C:
			s.collect()
		}
	}
}

// Busy is idle shutdown's view (power.BusyFunc): an unpack, check, scan
// or purge running, or a chunk in the last 3 minutes.
func (s *Service) Busy() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobs > 0 {
		return true, "setting up an app"
	}
	if !s.chunkAt.IsZero() && s.now().Sub(s.chunkAt) < busyAfterChunk {
		return true, "receiving an app"
	}
	return false, ""
}

// errUnreadable answers 503: apps.json is there but cannot be read.
var errUnreadable = errors.New("apps.json cannot be read")

// load is apps.json, read again when the file changed. Under s.mu. A
// missing file is no app; one that cannot be read changes nothing.
func (s *Service) load() (*Record, error) {
	key := statKey(config.AppsFile())
	if s.rec != nil && key == s.recKey {
		return s.rec, nil
	}
	if s.recErr != nil && key == s.recKey {
		return nil, s.recErr
	}
	r, err := Load(config.AppsFile())
	s.recKey = key
	if err != nil {
		log.Printf("apps: %v", err)
		s.rec, s.recErr = nil, fmt.Errorf("%w: %v", errUnreadable, err)
		return nil, s.recErr
	}
	s.rec, s.recErr = r, nil
	return r, nil
}

// save writes r as apps.json. Under s.mu. On an error the file and the
// cached record stay as they were.
func (s *Service) save(r *Record) error {
	if err := Save(config.AppsFile(), r); err != nil {
		return err
	}
	s.rec, s.recErr, s.recKey = r, nil, statKey(config.AppsFile())
	return nil
}

// change loads apps.json, lets f change a copy and saves it when f
// returns no error. Under s.mu.
func (s *Service) change(f func(r *Record) error) (*Record, error) {
	r, err := s.load()
	if err != nil {
		return nil, err
	}
	c := r.Clone()
	if err := f(c); err != nil {
		return nil, err
	}
	if err := s.save(c); err != nil {
		return nil, err
	}
	return c, nil
}

func statKey(path string) string {
	fi, err := os.Lstat(path)
	if err != nil {
		return "-"
	}
	var ino uint64
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		ino = uint64(st.Ino)
	}
	return fmt.Sprintf("%d:%d:%d", fi.Size(), fi.ModTime().UnixNano(), ino)
}

// state is id's appState, made when missing. Under s.mu.
func (s *Service) state(id string) *appState {
	st := s.states[id]
	if st == nil {
		st = &appState{}
		s.states[id] = st
	}
	return st
}

// begin marks id busy with op, false when another change runs. Under s.mu.
func (s *Service) begin(id, op string) bool {
	st := s.state(id)
	if st.op != "" {
		return false
	}
	st.op = op
	return true
}

// end clears id's change.
func (s *Service) end(id string) {
	s.mu.Lock()
	if st := s.states[id]; st != nil {
		st.op, st.job = "", nil
	}
	s.mu.Unlock()
	s.changed()
}

// steam asks for steam.json again after a person's change; never under
// s.mu, since the extensions' Steam lock calls SteamShortcuts.
func (s *Service) steam(reason string) {
	s.mu.Lock()
	f := s.syncSteam
	s.mu.Unlock()
	if _, err := f(reason, true); err != nil {
		log.Printf("apps: steam.json: %v", err)
	}
}

// changed asks the publisher for apps.state.
func (s *Service) changed() {
	select {
	case s.dirty <- struct{}{}:
	default:
	}
}

// publisher publishes apps.state when the document changed, at most every
// publishGap.
func (s *Service) publisher(ctx context.Context) {
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.dirty:
		}
		if wait := publishGap - s.now().Sub(last); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		last = s.now()
		s.publishDoc()
	}
}
