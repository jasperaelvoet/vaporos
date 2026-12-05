package userapps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/api"
	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/storage/steam"
)

// svcBox is the hook's PC (newHookBox: four apps, the system drive and
// SATA1TB) with vosd's Apps service on it, every seam a fake.
type svcBox struct {
	*hookBox
	s   *Service
	mux *http.ServeMux

	mu        sync.Mutex
	free      uint64
	running   []uint64
	game      bool
	streaming bool
	jobs      [][]string
	scan      func(args []string) ([]byte, error)
	unpack    func(args []string, progress func([]byte)) ([]byte, error)
	check     func(args []string) ([]byte, error)
	verify    func(ctx context.Context, args []string, progress func([]byte)) ([]byte, error)
	fetch     func(ctx context.Context, args []string, progress func([]byte)) ([]byte, error)
	syncs     []string
	launched  []string
	restarts  int
	events    int
}

func newSvcBox(t *testing.T) *svcBox {
	t.Helper()
	b := &svcBox{hookBox: newHookBox(t), free: 100 << 30}
	cfg := config.Defaults()
	cfg.Storage.Libraries = []config.Library{{UUID: testUUID, Label: "SATA1TB",
		Mountpoint: filepath.Join(gamedrive.MntBase, "SATA1TB"), FSType: "ext4"}}
	s := NewService(cfg)
	t.Cleanup(func() { s.cancel(); s.wg.Wait() })
	s.uid, s.gid = -1, -1
	s.free = func(string) (uint64, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.free, nil }
	s.runningApps = func() []uint64 { b.mu.Lock(); defer b.mu.Unlock(); return slices.Clone(b.running) }
	s.gameRunning = func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.game }
	s.publish = func(string, any) { b.mu.Lock(); b.events++; b.mu.Unlock() }
	s.steamIDs = func() map[uint32]bool { return map[uint32]bool{} }
	s.launch = func(_ context.Context, url string) error {
		b.mu.Lock()
		b.launched = append(b.launched, url)
		b.mu.Unlock()
		return nil
	}
	s.SetSteam(func(reason string, user bool) (bool, error) {
		if !user {
			t.Errorf("steam.json for %q asked as vosd's, not the person's", reason)
		}
		// As the extensions service does: steam.json from the provider.
		list, complete := s.SteamShortcuts()
		writeSteamJSON(t, "proton-cachyos-slr", list, complete)
		b.mu.Lock()
		b.syncs = append(b.syncs, reason)
		b.mu.Unlock()
		return true, nil
	}, func(context.Context, string) (bool, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.restarts++
		return true, nil
	}, func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.streaming })
	s.run = func(ctx context.Context, args []string, progress func([]byte)) ([]byte, error) {
		b.mu.Lock()
		b.jobs = append(b.jobs, slices.Clone(args))
		scan, unpack, check, verify, fetch := b.scan, b.unpack, b.check, b.verify, b.fetch
		b.mu.Unlock()
		switch {
		case args[0] == "fetch" && fetch != nil:
			return fetch(ctx, args, progress)
		case args[0] == "verify" && verify != nil:
			return verify(ctx, args, progress)
		case args[0] == "purge":
			return []byte("{}\n"), os.RemoveAll(args[2])
		case args[0] == "unpack" && unpack != nil:
			return unpack(args, progress)
		case args[0] == "scan" && len(args) > 3 && check != nil:
			return check(args)
		case args[0] == "scan" && scan != nil:
			return scan(args)
		}
		return []byte(`{"candidates":[]}`), nil
	}
	b.s = s
	b.mux = http.NewServeMux()
	s.register(muxRouter{b.mux})
	writeSteamJSON(t, "proton-cachyos-slr", nil, true)
	return b
}

// muxRouter serves the routes without the api's guards.
type muxRouter struct{ *http.ServeMux }

func (m muxRouter) Handle(method, path string, _ api.Access, h http.HandlerFunc) {
	m.HandleFunc(method+" /api/v1"+path, h)
}

// writeSteamJSON writes what vosd's steam.json says of the apps.
func writeSteamJSON(t *testing.T, tool string, list []extensions.SteamShortcut, complete bool) {
	t.Helper()
	type sc struct {
		Owner string `json:"owner"`
		Key   string `json:"key"`
	}
	d := struct {
		DefaultCompatTool string `json:"default_compat_tool"`
		Shortcuts         []sc   `json:"shortcuts"`
	}{DefaultCompatTool: tool, Shortcuts: []sc{}}
	for _, x := range list {
		if tool != "" {
			d.Shortcuts = append(d.Shortcuts, sc{Owner, x.Key})
		}
	}
	b, _ := json.Marshal(d)
	hookMust(t, os.MkdirAll(config.ExtDir(), 0o755))
	hookMust(t, os.WriteFile(config.ExtSteamPath(), b, 0o644))
}

// do sends one request from the local network.
func (b *svcBox) do(method, path string, body any) *httptest.ResponseRecorder {
	b.t.Helper()
	var r *http.Request
	switch v := body.(type) {
	case nil:
		r = httptest.NewRequest(method, "/api/v1"+path, nil)
	case []byte:
		r = httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(v))
		r.Header.Set("Content-Type", "application/octet-stream")
	default:
		j, _ := json.Marshal(v)
		r = httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(j))
		r.Header.Set("Content-Type", "application/json")
	}
	r.RemoteAddr = "192.168.1.20:50000"
	w := httptest.NewRecorder()
	b.mux.ServeHTTP(w, r)
	return w
}

func (b *svcBox) want(w *httptest.ResponseRecorder, code int, v any) {
	b.t.Helper()
	if w.Code != code {
		b.t.Fatalf("got %d %s, want %d", w.Code, w.Body, code)
	}
	if v != nil {
		hookMust(b.t, json.Unmarshal(w.Body.Bytes(), v))
	}
}

func (b *svcBox) reason(w *httptest.ResponseRecorder, code int, reason string) {
	b.t.Helper()
	var got map[string]any
	b.want(w, code, &got)
	if got["reason"] != reason {
		b.t.Fatalf("answer %s, want reason %q", w.Body, reason)
	}
}

func (b *svcBox) load() *Record {
	b.t.Helper()
	r, err := Load(config.AppsFile())
	hookMust(b.t, err)
	return r
}

// settle waits for the background jobs.
func (b *svcBox) settle() { b.s.wg.Wait() }

func (b *svcBox) jobList() [][]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.jobs)
}

func TestAddInstallerUploadFinish(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "  Heroes 4 ", "source": "installer", "disk": "/var",
		"files": []File{{"setup_h4 (1).exe", 20}, {"setup_h4 (1)-1.bin", 5}, {"extra/empty.txt", 0}}}), 201, &x)
	if x.Name != "Heroes 4" || x.State != StateReceiving || x.Phase != PhaseInstall || x.Installer != "setup_h4 (1).exe" ||
		x.Bytes != 25 || x.Received != 0 || x.Steam.Status != SteamPending || x.Drive.Label != "" || !x.Drive.Connected {
		t.Fatalf("added %+v", x)
	}
	if !ValidID(x.ID) || x.Key != x.ID || len(x.Files) != 3 || x.Files[2].Received != 0 {
		t.Fatalf("added %+v", x)
	}
	a := b.load().Find(x.ID)
	root := a.Root()
	fi, err := os.Stat(root)
	hookMust(t, err)
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("root is %v, want 0700", fi.Mode())
	}
	for _, rel := range []string{StartRel, "files/extra/empty.txt"} {
		if fi, err := os.Stat(filepath.Join(root, rel)); err != nil || fi.Size() != 0 {
			t.Errorf("%s: %v", rel, err)
		}
	}
	if len(b.syncs) != 1 {
		t.Fatalf("steam.json written %d times, want once", len(b.syncs))
	}

	path := "/apps/" + x.ID + "/files/0"
	if w := b.do("PUT", path+"?offset=0", map[string]any{}); w.Code != 415 {
		t.Fatalf("JSON body: %d", w.Code)
	}
	var got map[string]int64
	b.want(b.do("PUT", path+"?offset=4", []byte("MZ")), 409, &got)
	if got["received"] != 0 {
		t.Fatalf("409 says %v", got)
	}
	b.want(b.do("PUT", path+"?offset=0", []byte("MZ01234567")), 200, &got)
	if got["received"] != 10 {
		t.Fatalf("received %v", got)
	}
	b.want(b.do("PUT", path+"?offset=10", bytes.Repeat([]byte("x"), 11)), 400, nil)
	b.reason(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 409, "incomplete")
	b.want(b.do("PUT", path+"?offset=10", []byte("0123456789")), 200, &got)
	if body := hookRead(t, filepath.Join(root, "files/setup_h4 (1).exe")); body != "MZ012345670123456789" {
		t.Fatalf("installer holds %q", body)
	}
	if _, err := os.Stat(filepath.Join(root, "files/setup_h4 (1).exe.vos-part")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the part file stays: %v", err)
	}
	// The same chunk again, its answer lost: the file is complete.
	b.want(b.do("PUT", path+"?offset=20", []byte{}), 200, &got)
	if got["received"] != 20 {
		t.Fatalf("again: %v", got)
	}
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/1?offset=0", []byte("12345")), 200, nil)
	if busy, why := b.s.Busy(); !busy || why != "receiving an app" {
		t.Errorf("Busy() = %v %q", busy, why)
	}
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	if x.State != StateReady || x.Phase != PhaseInstall || x.Received != 25 || x.Job != nil || x.Used != 25 || x.Checked != CheckedUnchecked {
		t.Fatalf("finished %+v", x)
	}
	b.settle()
	if len(b.jobList()) != 0 {
		t.Fatalf("an installer ran %v", b.jobList())
	}
	// Finished again: as it is.
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, nil)
}

func TestAddRefusals(t *testing.T) {
	b := newSvcBox(t)
	files := []File{{"game.exe", 10}}
	add := func(body map[string]any) *httptest.ResponseRecorder { return b.do("POST", "/apps", body) }
	b.want(add(map[string]any{"name": "", "source": "exe", "disk": "/var", "files": files}), 400, nil)
	b.want(add(map[string]any{"name": "G", "source": "exe", "disk": "/var", "files": []File{{"../game.exe", 1}}}), 400, nil)
	b.want(add(map[string]any{"name": "G", "source": "exe", "disk": "/var/mnt/other", "files": files}), 400, nil)

	r := httptest.NewRequest("POST", "/api/v1/apps", strings.NewReader(`{}`))
	r.RemoteAddr = "203.0.113.9:4000"
	w := httptest.NewRecorder()
	b.mux.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("from the internet: %d", w.Code)
	}

	writeSteamJSON(t, "", nil, true)
	b.reason(add(map[string]any{"name": "G", "source": "exe", "disk": "/var", "files": files}), 409, "no-proton")
	writeSteamJSON(t, "proton-cachyos-slr", nil, true)

	b.free = 2<<30 + 5
	var need map[string]any
	b.want(add(map[string]any{"name": "G", "source": "exe", "disk": "/var", "files": files}), 507, &need)
	if need["code"] != ErrNoSpace || need["need"] != float64(10) || need["free"] != float64(5) {
		t.Fatalf("507 says %v", need)
	}
	b.free = 100 << 30

	b.mount(false)
	b.reason(add(map[string]any{"name": "G", "source": "exe", "disk": filepath.Join(gamedrive.MntBase, "SATA1TB"), "files": files}), 409, "drive")
	b.mount(true)

	for range 2 {
		b.want(add(map[string]any{"name": "G", "source": "exe", "disk": "/var", "files": files}), 201, nil)
	}
	b.reason(add(map[string]any{"name": "G", "source": "exe", "disk": "/var", "files": files}), 409, "too-many")
}

func TestAddOnGameDrive(t *testing.T) {
	b := newSvcBox(t)
	disk := filepath.Join(gamedrive.MntBase, "SATA1TB")
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Game", "source": "folder", "disk": disk,
		"files": []File{{"Game/game.exe", 2}}}), 201, &x)
	a := b.load().Find(x.ID)
	if a.UUID != testUUID || x.Drive.Label != "SATA1TB" {
		t.Fatalf("recorded %+v, answered %+v", a, x)
	}
	if got := hookRead(t, filepath.Join(a.Root(), gamedrive.Marker)); got != testUUID+"\n" {
		t.Fatalf("marker %q", got)
	}
	// A drive that went: no byte lands in its empty mount point.
	b.mount(false)
	b.reason(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("MZ")), 409, CodeNotConnected)
	b.mount(true)

	b.mu.Lock()
	b.scan = func([]string) ([]byte, error) {
		return []byte(`{"candidates":[{"target":"files/Game/game.exe","workdir":"files/Game","args":[],"label":"game","from":"files"}],"used":4096}`), nil
	}
	b.mu.Unlock()
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("MZ")), 200, nil)
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	if x.Job == nil || x.Job.Kind != "scan" {
		t.Fatalf("finish answered %+v", x)
	}
	b.settle()
	a = b.load().Find(x.ID)
	if a.State != StateReady || a.Target != "files/Game/game.exe" || a.Workdir != "files/Game" || a.Used != 4096 || a.ScannedAt == "" {
		t.Fatalf("after the scan %+v", a)
	}
}

func TestChunkNoSpace(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "exe", "disk": "/var",
		"files": []File{{"game.exe", 10}}}), 201, &x)
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("MZ")), 200, nil)
	b.free = 1 << 20 // under the reserve once written
	var got map[string]any
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=2", []byte("abc")), 507, &got)
	if got["code"] != ErrNoSpace {
		t.Fatalf("507 says %v", got)
	}
	part := filepath.Join(b.load().Find(x.ID).Root(), "files/game.exe.vos-part")
	if body := hookRead(t, part); body != "MZ" {
		t.Fatalf("not cut back: %q", body)
	}
}

func TestZipUnpackThenScan(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Zipped", "source": "archive", "disk": "/var",
		"files": []File{{"Game.zip", 3}}}), 201, &x)
	root := b.load().Find(x.ID).Root()
	b.mu.Lock()
	b.unpack = func(args []string, progress func([]byte)) ([]byte, error) {
		progress([]byte(`{"bytes":1,"total":2}`))
		hookWrite(t, filepath.Join(root, "files/Game/game.exe"), "MZ")
		hookMust(t, os.Remove(filepath.Join(root, "files/Game.zip")))
		return []byte("{}\n"), nil
	}
	b.scan = func([]string) ([]byte, error) {
		return []byte(`{"candidates":[{"target":"files/Game/game.exe","workdir":"files/Game","args":[],"label":"game","from":"files"},` +
			`{"target":"files/Game/tool.exe","workdir":"files/Game","args":[],"label":"tool","from":"files"}]}`), nil
	}
	b.mu.Unlock()
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("PK!")), 200, nil)
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	if x.State != StateUnpacking {
		t.Fatalf("finish answered %+v", x)
	}
	b.settle()
	jobs := b.jobList()
	if len(jobs) != 2 || !slices.Equal(jobs[0], []string{"unpack", "--files-root", root, "--archive=Game.zip"}) || jobs[1][0] != "scan" {
		t.Fatalf("jobs %q", jobs)
	}
	a := b.load().Find(x.ID)
	if a.State != StateReady || a.Target != "" || len(a.Candidates) != 2 || a.Error != "" {
		t.Fatalf("two programs: none picked, got %+v", a)
	}
}

func TestZipUnpackRefused(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Zipped", "source": "archive", "disk": "/var",
		"files": []File{{"Game.zip", 3}}}), 201, &x)
	b.mu.Lock()
	b.unpack = func([]string, func([]byte)) ([]byte, error) {
		return []byte(`{"refused":"bad-archive"}`), errors.New("exit status 1")
	}
	b.mu.Unlock()
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("PK!")), 200, nil)
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, nil)
	b.settle()
	if a := b.load().Find(x.ID); a.State != StateFailed || a.Error != ErrBadArchive {
		t.Fatalf("after a bad archive %+v", a)
	}
}

func TestJobRefusalCodes(t *testing.T) {
	b := newSvcBox(t)
	b.s.run = func(context.Context, []string, func([]byte)) ([]byte, error) {
		return []byte("detail\n{\"refused\":\"something-new\"}\n"), errors.New("exit status 1")
	}
	err := b.s.runJob(context.Background(), "scan", time.Second, []string{"scan"}, nil, nil)
	if err == nil || refusedCode(err) != "" {
		t.Fatalf("an unknown code: %v", err)
	}
	b.s.run = func(context.Context, []string, func([]byte)) ([]byte, error) {
		return []byte(`{"refused":"scan-failed"}`), errors.New("exit status 1")
	}
	err = b.s.runJob(context.Background(), "scan", time.Second, []string{"scan"}, nil, nil)
	if refusedCode(err) != ErrScanFailed {
		t.Fatalf("scan-failed: %v", err)
	}
}

// installed makes the install run of app id look ended: its marker is
// newer than its last scan, and older than the watch's grace.
func (b *svcBox) installed(id string) {
	root := b.app(id).Root()
	p := filepath.Join(root, InstallingRel)
	hookWrite(b.t, p, "")
	at := time.Now().Add(-2 * installGrace)
	hookMust(b.t, os.Chtimes(p, at, at))
}

func TestInstallWatchGrace(t *testing.T) {
	b := newSvcBox(t)
	b.installed(setupID)
	p := filepath.Join(b.app(setupID).Root(), InstallingRel)
	hookMust(t, os.Chtimes(p, time.Now(), time.Now()))
	b.s.watchInstalls()
	b.settle()
	if n := len(b.jobList()); n != 0 {
		t.Fatalf("scanned %d times within the grace, before the tile's reaper could show", n)
	}
	b.installed(setupID)
	b.s.watchInstalls()
	b.settle()
	if n := len(b.jobList()); n != 1 {
		t.Fatalf("scanned %d times after the grace, want once", n)
	}
}

func TestInstallWatch(t *testing.T) {
	b := newSvcBox(t)
	key := b.app(setupID).Key
	b.mu.Lock()
	b.running = []uint64{uint64(AppID(key))}
	b.scan = func([]string) ([]byte, error) {
		return []byte(`{"candidates":[` +
			`{"target":"pfx/drive_c/Game/game.exe","workdir":"pfx/drive_c/Game","args":["-x"],"label":"Game","from":"start-menu","new":true},` +
			`{"target":"pfx/drive_c/Game/editor.exe","workdir":"pfx/drive_c/Game","args":[],"label":"Editor","from":"program-files","new":true}]}`), nil
	}
	b.mu.Unlock()
	b.installed(setupID)
	b.s.watchInstalls()
	b.settle()
	if len(b.jobList()) != 0 {
		t.Fatalf("scanned while its tile runs: %v", b.jobList())
	}
	b.mu.Lock()
	b.running = nil
	b.mu.Unlock()
	b.s.watchInstalls()
	b.settle()
	a := b.load().Find(setupID)
	if a.Phase != PhasePlay || a.Target != "pfx/drive_c/Game/game.exe" || !slices.Equal(a.Args, []string{"-x"}) ||
		a.InstalledAt == "" || len(a.Candidates) != 2 {
		t.Fatalf("after the install run %+v", a)
	}
	b.s.watchInstalls()
	b.settle()
	if n := len(b.jobList()); n != 1 {
		t.Fatalf("scanned %d times, want once", n)
	}
}

func TestInstallWatchNothingFound(t *testing.T) {
	b := newSvcBox(t)
	b.installed(setupID)
	b.s.watchInstalls()
	b.settle()
	a := b.load().Find(setupID)
	if a.Phase != PhaseInstall || a.Error != ErrNothingFound || a.InstalledAt == "" {
		t.Fatalf("after an install run that left nothing %+v", a)
	}
}

func TestInstallWatchRunningByRecordedGameID(t *testing.T) {
	b := newSvcBox(t)
	key := b.app(setupID).Key
	writePrepared(t, map[string]any{"1": map[string]any{"apps/" + key: map[string]any{"appid": 7, "gameid": "123456"}}})
	b.mu.Lock()
	b.running = []uint64{123456}
	b.mu.Unlock()
	b.installed(setupID)
	b.s.watchInstalls()
	b.settle()
	if len(b.jobList()) != 0 {
		t.Fatalf("scanned while its tile runs under its recorded id")
	}
}

func writePrepared(t *testing.T, shortcuts map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"accounts": []string{"1"}, "shortcuts": shortcuts})
	hookWrite(t, filepath.Join(config.GamerHome, config.ExtGamerStateFile), string(b))
}

func TestRemove(t *testing.T) {
	b := newSvcBox(t)
	root := b.app(folderID).Root()
	b.mu.Lock()
	b.running = []uint64{uint64(AppID(folderID))}
	b.mu.Unlock()
	b.reason(b.do("DELETE", "/apps/"+folderID, nil), 409, "running")
	b.mu.Lock()
	b.running = nil
	b.mu.Unlock()
	b.want(b.do("DELETE", "/apps/"+folderID, nil), 200, nil)
	b.settle()
	r := b.load()
	if r.Find(folderID) != nil || !r.IsRetired(folderID) || len(r.Leftovers) != 0 {
		t.Fatalf("after removal %+v", r)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root stays: %v", err)
	}
	purged := false
	for _, j := range b.jobList() {
		if j[0] == "purge" && strings.HasPrefix(filepath.Base(j[2]), ".trash-"+folderID+"-") &&
			filepath.Dir(j[2]) == filepath.Dir(root) {
			purged = true
		}
	}
	if !purged {
		t.Fatalf("no purge of its trash: %v", b.jobList())
	}
	b.want(b.do("DELETE", "/apps/"+folderID, nil), 404, nil)
	b.want(b.do("PUT", "/apps/"+folderID+"/files/0?offset=0", []byte("MZ")), 410, nil)
}

func TestRemoveDriveGone(t *testing.T) {
	b := newSvcBox(t)
	root := b.app(msiID).Root()
	b.mount(false)
	b.want(b.do("DELETE", "/apps/"+msiID, nil), 200, nil)
	if r := b.load(); len(r.Leftovers) != 1 || r.Leftovers[0].ID != msiID {
		t.Fatalf("leftovers %+v", r.Leftovers)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("its files went with the drive gone: %v", err)
	}
	b.mount(true)
	b.s.sweep(false)
	b.settle()
	if r := b.load(); len(r.Leftovers) != 0 {
		t.Fatalf("leftovers stay %+v", r.Leftovers)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root stays: %v", err)
	}
}

func TestSweep(t *testing.T) {
	b := newSvcBox(t)
	sys, err := Folder("/var")
	hookMust(t, err)
	game, err := Folder(filepath.Join(gamedrive.MntBase, "SATA1TB"))
	hookMust(t, err)
	orphan := "az2cd3ef4gh"
	hookWrite(t, filepath.Join(sys.Dir(), orphan, "files/x"), "")
	hookWrite(t, filepath.Join(game.Dir(), orphan, "files/x"), "")
	hookWrite(t, filepath.Join(game.Dir(), ".trash-"+orphan+"-5/files/x"), "")
	b.s.sweep(true)
	b.settle()
	if _, err := os.Stat(filepath.Join(sys.Dir(), orphan)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the system drive's orphan stays: %v", err)
	}
	if _, err := os.Stat(filepath.Join(game.Dir(), orphan)); err != nil {
		t.Errorf("a game drive's folder no app here names went: %v", err)
	}
	if _, err := os.Stat(filepath.Join(game.Dir(), ".trash-"+orphan+"-5")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("trash stays: %v", err)
	}
	for _, id := range []string{setupID, heroesID} {
		if _, err := os.Stat(b.app(id).Root()); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func TestCollectAbandoned(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "exe", "disk": "/var",
		"files": []File{{"game.exe", 10}}}), 201, &x)
	b.s.collect()
	if b.load().Find(x.ID) == nil {
		t.Fatal("a fresh upload went")
	}
	b.s.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	b.s.collect()
	b.settle()
	if b.load().Find(x.ID) != nil {
		t.Fatal("an abandoned upload stays")
	}
}

func TestChange(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("PUT", "/apps/"+heroesID, map[string]any{"name": "Heroes III"}), 200, &x)
	if x.Name != "Heroes III" || len(b.syncs) != 1 {
		t.Fatalf("renamed %+v, %d syncs", x, len(b.syncs))
	}
	w := b.do("PUT", "/apps/"+heroesID, map[string]any{"args": []string{"50%"}})
	if w.Code != 400 || !strings.Contains(w.Body.String(), "argument") {
		t.Fatalf("bad args: %d %s", w.Code, w.Body)
	}
	b.mu.Lock()
	b.check = func(args []string) ([]byte, error) {
		if args[4] != "pfx/drive_c/games/x.exe" {
			return []byte(`{"refused":"not-a-program"}`), errors.New("exit status 1")
		}
		return []byte(`{"candidate":{"target":"pfx/drive_c/Games/X.exe","workdir":"pfx/drive_c/Games","args":[],"label":"X","from":"typed"}}`), nil
	}
	b.mu.Unlock()
	b.want(b.do("PUT", "/apps/"+heroesID, map[string]any{"target": "pfx/drive_c/nothing.exe"}), 400, nil)
	b.want(b.do("PUT", "/apps/"+heroesID, map[string]any{"target": "pfx/drive_c/games/x.exe", "args": []string{"-w"}}), 200, &x)
	if x.Target != "pfx/drive_c/Games/X.exe" || x.Workdir != "pfx/drive_c/Games" || !slices.Equal(x.Args, []string{"-w"}) {
		t.Fatalf("typed %+v", x)
	}
	if len(b.syncs) != 1 {
		t.Fatalf("what the tile starts restarted Steam")
	}
	b.want(b.do("PUT", "/apps/"+folderID, map[string]any{"phase": "install"}), 400, nil)
	b.want(b.do("PUT", "/apps/"+heroesID, map[string]any{"phase": "install"}), 200, &x)
	if x.Phase != PhaseInstall {
		t.Fatalf("run again %+v", x)
	}
}

func TestScanRoute(t *testing.T) {
	b := newSvcBox(t)
	b.mu.Lock()
	b.scan = func([]string) ([]byte, error) { return []byte(`{"refused":"scan-failed"}`), errors.New("exit 1") }
	b.mu.Unlock()
	var x DocApp
	b.want(b.do("POST", "/apps/"+folderID+"/scan", map[string]any{}), 200, &x)
	if x.Error != ErrScanFailed || x.Target != "files/Game/game.exe" || x.Job != nil {
		t.Fatalf("after a failed scan %+v", x)
	}
	b.mu.Lock()
	b.running = []uint64{steam.GameID(AppID(folderID))}
	b.mu.Unlock()
	b.reason(b.do("POST", "/apps/"+folderID+"/scan", map[string]any{}), 409, "running")
}

func TestStartAndSteamStatus(t *testing.T) {
	b := newSvcBox(t)
	b.reason(b.do("POST", "/apps/"+heroesID+"/start", map[string]any{}), 409, "not-streaming")
	b.streaming = true
	b.reason(b.do("POST", "/apps/"+heroesID+"/start", map[string]any{}), 409, "not-in-steam-yet")
	gid := steam.GameID(AppID(heroesID))
	writePrepared(t, map[string]any{
		"1": map[string]any{"apps/" + heroesID: map[string]any{"appid": int64(AppID(heroesID)), "gameid": fmt.Sprint(gid)},
			"apps/" + setupID: map[string]any{"deleted": true}},
	})
	b.game = true
	b.reason(b.do("POST", "/apps/"+heroesID+"/start", map[string]any{}), 409, "game-running")
	b.game = false
	b.want(b.do("POST", "/apps/"+heroesID+"/start", map[string]any{}), 200, nil)
	b.settle()
	if !slices.Equal(b.launched, []string{fmt.Sprint("steam://rungameid/", gid)}) {
		t.Fatalf("launched %v", b.launched)
	}

	var d Document
	b.want(b.do("GET", "/apps", nil), 200, &d)
	status := map[string]DocSteam{}
	for _, x := range d.Apps {
		status[x.ID] = x.Steam
	}
	if d.Local == nil || !*d.Local {
		t.Errorf("a request from the local network: local %v", d.Local)
	}
	if status[heroesID] != (DocSteam{SteamAdded, fmt.Sprint(gid)}) || status[setupID].Status != SteamDeleted ||
		status[msiID].Status != SteamOff || !d.Proton || !d.Streaming || len(d.Places) != 2 || !d.Places[1].OK ||
		d.Places[1].Label != "SATA1TB" || d.Limits.Chunk != 16<<20 {
		t.Fatalf("document %+v", d)
	}

	b.reason(b.do("POST", "/apps/"+heroesID+"/readd", map[string]any{}), 409, "not-deleted")
	var x DocApp
	b.want(b.do("POST", "/apps/"+setupID+"/readd", map[string]any{}), 200, &x)
	if x.Key == setupID || !strings.HasPrefix(x.Key, setupID+"-") || x.Steam.Status != SteamPending {
		t.Fatalf("added again %+v", x)
	}
	if !b.load().IsRetired(setupID) {
		t.Fatal("the old key is not retired")
	}
}

func TestRestartSteam(t *testing.T) {
	b := newSvcBox(t)
	b.game = true
	b.reason(b.do("POST", "/apps/restart-steam", map[string]any{}), 409, "game-running")
	b.game = false
	var got map[string]bool
	b.want(b.do("POST", "/apps/restart-steam", map[string]any{}), 200, &got)
	if !got["restarting"] || b.restarts != 1 {
		t.Fatalf("answered %v after %d restarts", got, b.restarts)
	}
}

func TestUnreadableRecord(t *testing.T) {
	b := newSvcBox(t)
	hookWrite(t, config.AppsFile(), `{"schema":2}`)
	b.want(b.do("GET", "/apps", nil), 503, nil)
	if list, complete := b.s.SteamShortcuts(); list != nil || complete {
		t.Fatalf("an unreadable apps.json listed %v, %v", list, complete)
	}
}

func TestSteamShortcuts(t *testing.T) {
	b := newSvcBox(t)
	list, complete := b.s.SteamShortcuts()
	if !complete || len(list) != 4 {
		t.Fatalf("listed %v, %v", list, complete)
	}
	a := b.app(msiID)
	sc := list[1]
	if sc.Key != a.Key || sc.Name != a.Name || sc.Exe != filepath.Join(a.Root(), StartRel) || sc.StartDir != a.Root() {
		t.Fatalf("listed %+v", sc)
	}
}

func TestBusyJobs(t *testing.T) {
	b := newSvcBox(t)
	started, release := make(chan struct{}), make(chan struct{})
	b.s.run = func(context.Context, []string, func([]byte)) ([]byte, error) {
		close(started)
		<-release
		return []byte(`{"candidates":[]}`), nil
	}
	go func() { _ = b.s.runJob(context.Background(), "scan", time.Second, []string{"scan"}, nil, nil) }()
	<-started
	if busy, why := b.s.Busy(); !busy || why != "setting up an app" {
		t.Errorf("Busy() = %v %q", busy, why)
	}
	close(release)
}

// forget drops what vosd keeps beside apps.json, as a restart does.
func (b *svcBox) forget() {
	b.s.mu.Lock()
	b.s.states = map[string]*appState{}
	b.s.mu.Unlock()
}

func (b *svcBox) docApp(id string) DocApp {
	b.t.Helper()
	d, err := b.s.Document()
	hookMust(b.t, err)
	for _, x := range d.Apps {
		if x.ID == id {
			return x
		}
	}
	b.t.Fatalf("no app %s in the document", id)
	return DocApp{}
}

// A drive that is not there says nothing of what an upload received: the
// zeros it reads are never kept, and a complete file is never sent again.
func TestReceivedDriveGone(t *testing.T) {
	b := newSvcBox(t)
	disk := filepath.Join(gamedrive.MntBase, "SATA1TB")
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "GOG", "source": "installer", "disk": disk,
		"files": []File{{"setup.exe", 4}, {"setup-1.bin", 3}}}), 201, &x)
	files := "/apps/" + x.ID + "/files/"
	b.want(b.do("PUT", files+"0?offset=0", []byte("MZ01")), 200, nil)

	b.forget()
	b.mount(false)
	if d := b.docApp(x.ID); d.Drive.Connected || d.Received != 0 {
		t.Fatalf("with the drive gone %+v", d)
	}
	b.reason(b.do("PUT", files+"0?offset=0", []byte("MZ01")), 409, CodeNotConnected)
	b.mount(true)

	var got map[string]int64
	b.want(b.do("PUT", files+"0?offset=0", []byte("MZ01")), 409, &got)
	if got["received"] != 4 {
		t.Fatalf("a complete file: %v", got)
	}
	// Even when what vosd keeps is wrong, a complete file is not written over.
	b.s.mu.Lock()
	b.s.states[x.ID].received = []int64{0, 0}
	b.s.mu.Unlock()
	b.want(b.do("PUT", files+"0?offset=0", []byte("XXXX")), 409, &got)
	if got["received"] != 4 {
		t.Fatalf("a complete file, kept as 0: %v", got)
	}
	root := b.load().Find(x.ID).Root()
	if body := hookRead(t, filepath.Join(root, "files/setup.exe")); body != "MZ01" {
		t.Fatalf("written over: %q", body)
	}
	b.want(b.do("PUT", files+"1?offset=0", []byte("abc")), 200, nil)
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	if x.State != StateReady || x.Used != 7 {
		t.Fatalf("finished %+v", x)
	}
}

// A .vos-part that holds every byte (its rename failed, or vosd stopped
// before it) is completed by the next chunk or by finish, never left.
func TestCompletePart(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "installer", "disk": "/var",
		"files": []File{{"setup.exe", 4}, {"setup-1.bin", 2}}}), 201, &x)
	root := b.load().Find(x.ID).Root()
	hookWrite(t, filepath.Join(root, "files/setup.exe.vos-part"), "MZ01")
	hookWrite(t, filepath.Join(root, "files/setup-1.bin.vos-part"), "ab")
	b.forget()

	var got map[string]int64
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=4", []byte{}), 200, &got)
	if got["received"] != 4 || hookRead(t, filepath.Join(root, "files/setup.exe")) != "MZ01" {
		t.Fatalf("a retried last chunk: %v", got)
	}
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	for _, f := range []string{"setup.exe", "setup-1.bin"} {
		if _, err := os.Stat(filepath.Join(root, "files", f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		if _, err := os.Stat(filepath.Join(root, "files", f+partSuffix)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s's part stays: %v", f, err)
		}
	}
	if x.State != StateReady {
		t.Fatalf("finished %+v", x)
	}
}

// A chunk never makes the app's folders: one whose files/ is gone (as in
// the empty mount point a drive leaves) is files-missing.
func TestChunkMakesNoFolder(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "exe", "disk": "/var",
		"files": []File{{"game.exe", 4}}}), 201, &x)
	root := b.load().Find(x.ID).Root()
	hookMust(t, os.RemoveAll(filepath.Join(root, "files")))
	b.reason(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("MZ")), 409, CodeFilesMissing)
	if _, err := os.Stat(filepath.Join(root, "files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a chunk made files/: %v", err)
	}
}

// An unpack whose drive is not there waits in unpacking, and runs once the
// drive is back.
func TestUnpackWaitsForDrive(t *testing.T) {
	b := newSvcBox(t)
	disk := filepath.Join(gamedrive.MntBase, "SATA1TB")
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Zipped", "source": "archive", "disk": disk,
		"files": []File{{"Game.zip", 3}}}), 201, &x)
	root := b.load().Find(x.ID).Root()
	b.mu.Lock()
	b.unpack = func([]string, func([]byte)) ([]byte, error) {
		return []byte(`{"refused":"drive-not-connected"}`), errors.New("exit status 1")
	}
	b.mu.Unlock()
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("PK!")), 200, nil)
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, nil)
	b.settle()
	if a := b.load().Find(x.ID); a.State != StateUnpacking || a.Error != "" {
		t.Fatalf("a drive pulled during the unpack: %+v", a)
	}

	// Not there at vosd's start, its zip out of sight: never "unpacked".
	b.mount(false)
	hookMust(t, os.Rename(filepath.Join(root, "files/Game.zip"), filepath.Join(b.root, "away.zip")))
	before := len(b.jobList())
	b.s.resume()
	b.settle()
	if a := b.load().Find(x.ID); a.State != StateUnpacking || len(b.jobList()) != before {
		t.Fatalf("with the drive gone %+v, jobs %v", a, b.jobList()[before:])
	}

	hookMust(t, os.Rename(filepath.Join(b.root, "away.zip"), filepath.Join(root, "files/Game.zip")))
	b.mount(true)
	b.mu.Lock()
	b.unpack = func([]string, func([]byte)) ([]byte, error) {
		hookWrite(t, filepath.Join(root, "files/Game/game.exe"), "MZ")
		hookMust(t, os.Remove(filepath.Join(root, "files/Game.zip")))
		return []byte("{}\n"), nil
	}
	b.mu.Unlock()
	b.s.sweep(false)
	b.settle()
	if a := b.load().Find(x.ID); a.State != StateReady {
		t.Fatalf("with the drive back %+v", a)
	}
}

// An upload whose drive is away is not judged abandoned: its age is not
// known.
func TestCollectDriveGone(t *testing.T) {
	b := newSvcBox(t)
	disk := filepath.Join(gamedrive.MntBase, "SATA1TB")
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "exe", "disk": disk,
		"files": []File{{"game.exe", 10}}}), 201, &x)
	b.s.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	b.mount(false)
	b.s.collect()
	b.settle()
	if b.load().Find(x.ID) == nil {
		t.Fatal("removed while its drive is away")
	}
	b.mount(true)
	b.s.collect()
	b.settle()
	if b.load().Find(x.ID) != nil {
		t.Fatal("an abandoned upload on a drive that is back stays")
	}
}

// An add cut short by vosd's stop: no folder, the app goes; a folder
// without its start file gets it again.
func TestRepairAdd(t *testing.T) {
	b := newSvcBox(t)
	add := func() string {
		var x DocApp
		b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "exe", "disk": "/var",
			"files": []File{{"game.exe", 10}}}), 201, &x)
		return x.ID
	}
	gone, half := add(), add()
	hookMust(t, os.RemoveAll(b.load().Find(gone).Root()))
	start := filepath.Join(b.load().Find(half).Root(), StartRel)
	hookMust(t, os.Remove(start))
	b.forget()
	b.s.repair()
	b.settle()
	r := b.load()
	if r.Find(gone) != nil || !r.IsRetired(gone) {
		t.Errorf("an app without its folder stays")
	}
	if r.Find(half) == nil {
		t.Fatal("an app with its folder went")
	}
	if _, err := os.Stat(start); err != nil {
		t.Errorf("start file: %v", err)
	}
	b.want(b.do("PUT", "/apps/"+half+"/files/0?offset=0", []byte("MZ")), 200, nil)
}

// Choosing a program is the next step that works: it clears a scan's error.
func TestChangeClearsScanError(t *testing.T) {
	b := newSvcBox(t)
	b.mu.Lock()
	b.scan = func([]string) ([]byte, error) { return []byte(`{"refused":"scan-failed"}`), errors.New("exit 1") }
	b.check = func([]string) ([]byte, error) {
		return []byte(`{"candidate":{"target":"files/Game/game.exe","workdir":"files/Game","args":[],"label":"game","from":"typed"}}`), nil
	}
	b.mu.Unlock()
	var x DocApp
	b.want(b.do("POST", "/apps/"+folderID+"/scan", map[string]any{}), 200, &x)
	if x.Error != ErrScanFailed {
		t.Fatalf("after a failed scan %+v", x)
	}
	b.want(b.do("PUT", "/apps/"+folderID, map[string]any{"target": "files/game/GAME.exe"}), 200, &x)
	if x.Error != "" || x.Target != "files/Game/game.exe" {
		t.Fatalf("after choosing a program %+v", x)
	}
}

// A program's shortcuts can say a lot: what one app's candidates take in
// apps.json is bounded, so its record still saves.
func TestScanCandidatesBudget(t *testing.T) {
	var res ScanResult
	for i := range MaxCandidates {
		args := make([]string, MaxArgs)
		for j := range args {
			args[j] = strings.Repeat("&", MaxArgBytes)
		}
		res.Candidates = append(res.Candidates, ScanCandidate{Candidate: Candidate{
			Target: fmt.Sprintf("pfx/drive_c/%s/%d.exe", strings.Repeat("&", 200), i), Workdir: "pfx/drive_c",
			Args: args, Label: "x", From: FromStartMenu}})
	}
	a := &App{ID: setupID, Key: setupID, Name: "G", Kind: KindWindows, Source: SourceExe, Disk: "/var", FilesDisk: "/var",
		Files: []File{{"g.exe", 1}}, State: StateReady, Phase: PhasePlay, Args: []string{}, Created: "2026-12-03T10:00:00Z"}
	applyScan(a, &res, "2026-12-03T11:00:00Z", scanAgain)
	if len(a.Candidates) == 0 || len(a.Candidates) == MaxCandidates {
		t.Fatalf("kept %d candidates", len(a.Candidates))
	}
	b, err := json.Marshal(a.Candidates)
	hookMust(t, err)
	if len(b) > MaxCandidateBytes+len(a.Candidates)+2 {
		t.Fatalf("candidates take %d bytes", len(b))
	}
	if _, err := Encode(&Record{Schema: Schema, Apps: []*App{a}}); err != nil {
		t.Fatal(err)
	}
}

// A scan of an install run whose result could not be saved is tried again
// only after rescanAfter, not on every tick.
func TestInstallWatchBacksOff(t *testing.T) {
	b := newSvcBox(t)
	b.installed(setupID)
	mt, err := modTime(b.app(setupID).Root(), InstallingRel)
	hookMust(t, err)
	b.s.mu.Lock()
	st := b.s.state(setupID)
	st.tried, st.triedAt = mt, time.Now()
	b.s.mu.Unlock()
	b.s.watchInstalls()
	b.settle()
	if n := len(b.jobList()); n != 0 {
		t.Fatalf("scanned %d times again at once", n)
	}
	b.s.now = func() time.Time { return time.Now().Add(rescanAfter) }
	b.s.watchInstalls()
	b.settle()
	if n := len(b.jobList()); n != 1 {
		t.Fatalf("scanned %d times after the backoff, want once", n)
	}
}

// places' free moves in steps, so apps.state does not follow every write.
func TestPlacesFreeSteps(t *testing.T) {
	b := newSvcBox(t)
	doc := func() []byte {
		d, err := b.s.Document()
		hookMust(t, err)
		j, _ := json.Marshal(d)
		return j
	}
	b.free = 100<<30 + 1000
	one := doc()
	b.free = 100<<30 + 5<<20
	if !bytes.Equal(one, doc()) {
		t.Fatal("a few MB written changed the document")
	}
	d, _ := b.s.Document()
	if d.Places[0].Free%freeStep != 0 {
		t.Fatalf("free %d", d.Places[0].Free)
	}
}

// A chunk that waited for the upload lock behind a removal or a finish
// does not write.
func TestChunkAfterChange(t *testing.T) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "exe", "disk": "/var",
		"files": []File{{"game.exe", 4}}}), 201, &x)
	b.s.mu.Lock()
	st := b.s.state(x.ID)
	b.s.mu.Unlock()
	st.up.Lock()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("MZ")) }()
	time.Sleep(50 * time.Millisecond)
	b.s.mu.Lock()
	st.op = "finish"
	b.s.mu.Unlock()
	st.up.Unlock()
	b.reason(<-done, 409, "busy")
}

func TestAddSplit(t *testing.T) {
	b := newSvcBox(t)
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Witcher", "source": "installer", "disk": "/var", "files_disk": game,
		"files": []File{{"readme.txt", 1}, {"setup_witcher.exe", 2}, {"setup_witcher-1.bin", 3}}}), 201, &x)
	if x.Disk != "/var" || x.FilesDisk != game || x.Drive.Label != "" || x.FilesDrive.Label != "SATA1TB" ||
		x.Installer != "setup_witcher.exe" || !slices.Equal(x.Installers, []string{"setup_witcher.exe"}) {
		t.Fatalf("added %+v", x)
	}
	a := b.load().Find(x.ID)
	if a.UUID != "" || a.FilesUUID != testUUID || !a.Split() {
		t.Fatalf("recorded %+v", a)
	}
	root, froot := a.Root(), a.FilesRoot()
	if got := hookRead(t, filepath.Join(froot, gamedrive.Marker)); got != testUUID+"\n" {
		t.Fatalf("files root's marker %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, StartRel)); err != nil {
		t.Fatalf("the app's root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("files/ in the app's root: %v", err)
	}
	for i, body := range []string{"r", "MZ", "bin"} {
		b.want(b.do("PUT", fmt.Sprintf("/apps/%s/files/%d?offset=0", x.ID, i), []byte(body)), 200, nil)
	}
	if got := hookRead(t, filepath.Join(froot, "files/setup_witcher-1.bin")); got != "bin" {
		t.Fatalf("on the files drive: %q", got)
	}
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, nil)
	a = b.load().Find(x.ID)
	if a.State != StateReady || a.FilesUsed != 6 || a.Used != 0 {
		t.Fatalf("finished %+v", a)
	}
	a.Used = 100
	b.save2(a)
	if d := b.docApp(x.ID); d.Used != 106 {
		t.Fatalf("used %d, want both roots", d.Used)
	}

	// Its files drive away: the add's root on /var stays, the files are
	// not there.
	b.mount(false)
	if d := b.docApp(x.ID); d.Drive.Connected != true || d.FilesDrive.Connected {
		t.Fatalf("files drive away: %+v %+v", d.Drive, d.FilesDrive)
	}
}

// save2 writes a in place of its record's app.
func (b *svcBox) save2(a *App) {
	b.t.Helper()
	r := b.load()
	for i, x := range r.Apps {
		if x.ID == a.ID {
			r.Apps[i] = a
		}
	}
	hookMust(b.t, Save(config.AppsFile(), r))
}

func TestAddSplitRefusals(t *testing.T) {
	b := newSvcBox(t)
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	add := func(body map[string]any) *httptest.ResponseRecorder { return b.do("POST", "/apps", body) }
	setup := []File{{"setup.exe", 10}}
	b.want(add(map[string]any{"name": "G", "source": "exe", "disk": "/var", "files_disk": game, "files": []File{{"g.exe", 1}}}), 400, nil)
	b.want(add(map[string]any{"name": "G", "source": "archive", "disk": "/var", "files_disk": game, "files": []File{{"g.zip", 1}}}), 400, nil)
	b.want(add(map[string]any{"name": "G", "source": "installer", "disk": "/var", "files_disk": "/var/mnt/other", "files": setup}), 400, nil)
	b.want(add(map[string]any{"name": "G", "source": "installer", "disk": "/var", "files": []File{{"readme.txt", 1}}}), 400, nil)
	b.want(add(map[string]any{"name": "G", "source": "installer", "disk": "/var", "files": setup, "installer": "other.exe"}), 400, nil)

	var got map[string]any
	b.mount(false)
	b.want(add(map[string]any{"name": "G", "source": "installer", "disk": "/var", "files_disk": game, "files": setup}), 409, &got)
	if got["reason"] != "drive" || got["disk"] != game {
		t.Fatalf("409 says %v", got)
	}
	b.mount(true)

	// Room is counted on the files drive, with a game drive's reserve.
	b.free = 1<<30 + 5
	b.want(add(map[string]any{"name": "G", "source": "installer-archive", "disk": "/var", "files_disk": game,
		"files": []File{{"g.7z", 10}}}), 507, &got)
	if got["code"] != ErrNoSpace || got["need"] != float64(20) || got["free"] != float64(5) || got["disk"] != game {
		t.Fatalf("507 says %v", got)
	}
	b.free = 100 << 30
	if len(b.load().Apps) != 4 {
		t.Fatalf("a refused add was recorded")
	}
}

func installerArchiveBox(t *testing.T, out string) (*svcBox, DocApp) {
	b := newSvcBox(t)
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "Disc", "source": "installer-archive", "disk": "/var",
		"files": []File{{"Disc.iso", 3}}}), 201, &x)
	if x.Phase != PhaseInstall || x.Installer != "" || len(x.Installers) != 0 {
		t.Fatalf("added %+v", x)
	}
	root := b.load().Find(x.ID).Root()
	answered := make(chan struct{}) // finish's answer comes first
	b.mu.Lock()
	b.unpack = func(args []string, _ func([]byte)) ([]byte, error) {
		<-answered
		if strings.Contains(out, "refused") {
			return []byte(out), errors.New("exit status 1")
		}
		hookMust(t, os.Remove(filepath.Join(root, "files/Disc.iso")))
		return []byte(out), nil
	}
	b.mu.Unlock()
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("iso")), 200, nil)
	b.want(b.do("POST", "/apps/"+x.ID+"/finish", map[string]any{}), 200, &x)
	close(answered)
	if x.State != StateUnpacking {
		t.Fatalf("finish answered %+v", x)
	}
	b.settle()
	return b, x
}

func TestInstallerArchiveUnpacked(t *testing.T) {
	b, x := installerArchiveBox(t, `{"bytes":7,"installers":["setup/SETUP.EXE","setup/../x.exe","setup/a/AUTORUN.EXE","setup/setup.exe"]}`)
	a := b.load().Find(x.ID)
	if a.State != StateReady || a.Phase != PhaseInstall || a.Used != 7 || a.Installer != "setup/SETUP.EXE" ||
		!slices.Equal(a.Installers, []string{"setup/SETUP.EXE", "setup/a/AUTORUN.EXE"}) {
		t.Fatalf("unpacked %+v", a)
	}
	for _, j := range b.jobList() {
		if j[0] == "scan" {
			t.Fatalf("a setup was scanned: %q", b.jobList())
		}
	}
	// The installer is picked from the list, in ready only.
	b.want(b.do("PUT", "/apps/"+x.ID, map[string]any{"installer": "setup/other.exe"}), 400, nil)
	var d DocApp
	b.want(b.do("PUT", "/apps/"+x.ID, map[string]any{"installer": "setup/a/AUTORUN.EXE"}), 200, &d)
	if d.Installer != "setup/a/AUTORUN.EXE" {
		t.Fatalf("picked %+v", d)
	}
	b.want(b.do("PUT", "/apps/"+folderID, map[string]any{"installer": "setup.exe"}), 400, nil)
	a = b.load().Find(x.ID)
	a.State, a.Installer, a.Installers = StateUnpacking, "", []string{}
	b.save2(a)
	b.reason(b.do("PUT", "/apps/"+x.ID, map[string]any{"installer": "setup/SETUP.EXE"}), 409, "not-ready")
}

func TestInstallerArchiveNoInstaller(t *testing.T) {
	b, x := installerArchiveBox(t, `{"bytes":7}`)
	a := b.load().Find(x.ID)
	if a.State != StateFailed || a.Error != ErrNoInstaller || a.Installer != "" || len(a.Installers) != 0 {
		t.Fatalf("no installer: %+v", a)
	}
	// No phase clears a failed app's error.
	for _, code := range []string{ErrNoInstaller, ErrUDFDisc} {
		a = b.load().Find(x.ID)
		a.Error = code
		b.save2(a)
		for _, phase := range []string{PhaseInstall, PhasePlay} {
			b.reason(b.do("PUT", "/apps/"+x.ID, map[string]any{"phase": phase}), 409, "not-ready")
			if a := b.load().Find(x.ID); a.State != StateFailed || a.Error != code || a.Phase != PhaseInstall {
				t.Fatalf("after phase %s: %+v", phase, a)
			}
		}
	}
}

// An unpack cut short after the archive went: the installers are listed
// again, not unpacked.
func TestInstallerArchiveResume(t *testing.T) {
	b, x := installerArchiveBox(t, `{"bytes":7,"installers":["setup/setup.exe"]}`)
	a := b.load().Find(x.ID)
	a.State, a.Installer, a.Installers = StateUnpacking, "", []string{}
	b.save2(a)
	b.forget()
	b.mu.Lock()
	b.jobs = nil
	b.unpack = nil
	b.mu.Unlock()
	b.s.run = func(_ context.Context, args []string, _ func([]byte)) ([]byte, error) {
		b.mu.Lock()
		b.jobs = append(b.jobs, slices.Clone(args))
		b.mu.Unlock()
		switch args[0] {
		case "installers":
			return []byte(`{"bytes":9,"installers":["setup/setup.exe"]}`), nil
		case "verify":
			return []byte(`{"checked":"ok","damaged":[],"files":1,"bytes":9}`), nil
		}
		return nil, fmt.Errorf("ran %q", args)
	}
	b.s.resume()
	b.settle()
	jobs := b.jobList()
	if len(jobs) != 2 || !slices.Equal(jobs[0], []string{"installers", "--files-root", a.FilesRoot()}) ||
		!slices.Equal(jobs[1], []string{"verify", "--files-root", a.FilesRoot()}) {
		t.Fatalf("jobs %q", jobs)
	}
	if a = b.load().Find(x.ID); a.State != StateReady || a.Installer != "setup/setup.exe" || a.Used != 9 || a.Checked != CheckedOK {
		t.Fatalf("resumed %+v", a)
	}
}

func TestInstallerArchiveRefused(t *testing.T) {
	for code, want := range map[string]string{ErrUDFDisc: ErrUDFDisc, ErrMultiPart: ErrMultiPart,
		ErrBadArchive: ErrBadArchive, "something-new": ErrUnpackFailed} {
		b, x := installerArchiveBox(t, `{"refused":"`+code+`"}`)
		if a := b.load().Find(x.ID); a.State != StateFailed || a.Error != want {
			t.Fatalf("%s: %+v", code, a)
		}
	}
}

func TestRemoveSplit(t *testing.T) {
	b := newSvcBox(t)
	root, froot := b.split()
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	b.mount(false)
	b.want(b.do("DELETE", "/apps/"+setupID, nil), 200, nil)
	b.settle()
	r := b.load()
	if len(r.Leftovers) != 1 || r.Leftovers[0].ID != setupID || r.Leftovers[0].Disk != game || r.Leftovers[0].UUID != testUUID {
		t.Fatalf("leftovers %+v", r.Leftovers)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the system drive's root stays: %v", err)
	}
	if _, err := os.Stat(froot); err != nil {
		t.Fatalf("the files went with their drive away: %v", err)
	}
	b.mount(true)
	b.s.sweep(false)
	b.settle()
	if r := b.load(); len(r.Leftovers) != 0 {
		t.Fatalf("leftovers stay %+v", r.Leftovers)
	}
	if _, err := os.Stat(froot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("files root stays: %v", err)
	}
}

// A leftover whose folder is now another drive's is forgotten, its
// folder left as it is.
func TestLeftoverOtherDrive(t *testing.T) {
	b := newSvcBox(t)
	root := b.app(msiID).Root()
	b.mount(false)
	b.want(b.do("DELETE", "/apps/"+msiID, nil), 200, nil)
	b.mount(true)
	hookWrite(t, filepath.Join(root, gamedrive.Marker), "00000000-0000-0000-0000-000000000000\n")
	b.s.sweep(false)
	b.settle()
	if r := b.load(); len(r.Leftovers) != 0 {
		t.Fatalf("leftovers stay %+v", r.Leftovers)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("another drive's folder went: %v", err)
	}
}

func TestCollectSplit(t *testing.T) {
	b := newSvcBox(t)
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "installer", "disk": "/var", "files_disk": game,
		"files": []File{{"setup.exe", 10}}}), 201, &x)
	b.want(b.do("PUT", "/apps/"+x.ID+"/files/0?offset=0", []byte("MZ")), 200, nil)
	b.s.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	b.mount(false)
	b.s.collect()
	b.settle()
	if b.load().Find(x.ID) == nil {
		t.Fatal("removed while its files drive is away")
	}
	b.mount(true)
	b.s.collect()
	b.settle()
	if b.load().Find(x.ID) != nil {
		t.Fatal("an abandoned upload on its files drive stays")
	}
}

// An add cut short before its files root was made goes like one with no
// root at all; one missing the files root's marker gets it again.
func TestRepairSplit(t *testing.T) {
	b := newSvcBox(t)
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	add := func() *App {
		var x DocApp
		b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "installer", "disk": "/var", "files_disk": game,
			"files": []File{{"setup.exe", 10}}}), 201, &x)
		return b.load().Find(x.ID)
	}
	gone, half := add(), add()
	hookMust(t, os.RemoveAll(gone.FilesRoot()))
	marker := filepath.Join(half.FilesRoot(), gamedrive.Marker)
	hookMust(t, os.Remove(marker))
	b.forget()
	b.mount(false)
	b.s.repair()
	b.settle()
	if b.load().Find(gone.ID) == nil {
		t.Fatal("judged with its files drive away")
	}
	b.mount(true)
	b.forget()
	b.s.repair()
	b.settle()
	r := b.load()
	if r.Find(gone.ID) != nil || !r.IsRetired(gone.ID) {
		t.Errorf("an app without its files root stays")
	}
	if _, err := os.Stat(gone.Root()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its other root stays: %v", err)
	}
	if got := hookRead(t, marker); got != testUUID+"\n" {
		t.Errorf("marker %q", got)
	}
}
