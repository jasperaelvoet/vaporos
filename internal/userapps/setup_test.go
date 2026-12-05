package userapps

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

var setupFiles = []File{{"Runtime Setup.exe", 4}, {"data/a.bin", 3}, {"data/empty.txt", 0}}

func TestAddSetup(t *testing.T) {
	b := newSvcBox(t)
	root := b.app(heroesID).Root()
	base := "/apps/" + heroesID + "/setup"
	var x DocApp
	b.want(b.do("POST", base, map[string]any{"files": setupFiles}), 201, &x)
	ad := x.Adding
	if ad == nil || ad.Folder != "added-1" || ad.Installer != "added-1/Runtime Setup.exe" || ad.Bytes != 7 || ad.Received != 0 ||
		len(ad.Files) != 3 || ad.Files[1].Path != "added-1/data/a.bin" {
		t.Fatalf("adding %+v", ad)
	}
	if x.State != StateReady || x.Phase != PhasePlay || x.Installer != "setup.exe" || len(x.Files) != 1 {
		t.Fatalf("the app changed before the setup is there: %+v", x)
	}
	if fi, err := os.Stat(filepath.Join(root, "files/added-1/data/empty.txt")); err != nil || fi.Size() != 0 {
		t.Fatalf("the empty file: %v", err)
	}
	b.reason(b.do("POST", base, map[string]any{"files": setupFiles}), 409, "adding")

	var got map[string]int64
	b.want(b.do("PUT", base+"/files/0?offset=0", []byte("MZ")), 200, &got)
	if got["received"] != 2 {
		t.Fatalf("received %v", got)
	}
	if d := b.docApp(heroesID); d.Adding.Received != 2 || d.Adding.Files[0].Received != 2 || d.Received != 2 {
		t.Fatalf("document after a chunk: %+v, the app's own %d", d.Adding, d.Received)
	}
	b.reason(b.do("POST", base+"/finish", map[string]any{}), 409, "incomplete")
	// The app's own files are complete, as before.
	b.want(b.do("PUT", "/apps/"+heroesID+"/files/0?offset=2", []byte{}), 200, nil)
	b.want(b.do("PUT", base+"/files/3?offset=0", []byte("x")), 404, nil)
	b.want(b.do("PUT", base+"/files/0?offset=2", []byte("ab")), 200, nil)
	b.want(b.do("PUT", base+"/files/1?offset=0", []byte("bin")), 200, nil)
	if busy, why := b.s.Busy(); !busy || why != "receiving an app" {
		t.Errorf("Busy() = %v %q", busy, why)
	}
	b.want(b.do("POST", base+"/finish", map[string]any{}), 200, &x)
	if x.Adding != nil || x.Phase != PhaseInstall || x.Installer != "added-1/Runtime Setup.exe" ||
		!slices.Equal(x.Installers, []string{"setup.exe", "added-1/Runtime Setup.exe"}) || x.Used != 7 ||
		x.Target != "pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe" {
		t.Fatalf("finished %+v", x)
	}
	a := b.load().Find(heroesID)
	if a.Adding != nil || len(a.Added) != 3 || a.Added[0].Path != "added-1/Runtime Setup.exe" || len(a.Files) != 1 {
		t.Fatalf("recorded %+v", a)
	}
	if body := hookRead(t, filepath.Join(root, "files/added-1/Runtime Setup.exe")); body != "MZab" {
		t.Fatalf("the installer holds %q", body)
	}
	// Finished again: as it is. Nothing is being added any more.
	b.want(b.do("POST", base+"/finish", map[string]any{}), 200, nil)
	b.reason(b.do("PUT", base+"/files/0?offset=4", []byte{}), 409, "no-setup")
	b.reason(b.do("DELETE", base, nil), 409, "no-setup")

	// Its install run ends: the program picked before stays, though the
	// run made a shortcut of its own.
	b.mu.Lock()
	b.scan = func([]string) ([]byte, error) {
		return []byte(`{"candidates":[` +
			`{"target":"pfx/drive_c/Runtime/runtime.exe","workdir":"pfx/drive_c/Runtime","args":[],"label":"Runtime","from":"start-menu","new":true},` +
			`{"target":"pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe","workdir":"pfx/drive_c/GOG Games/HoMM 3","args":[],"label":"Heroes","from":"start-menu","new":false}]}`), nil
	}
	b.mu.Unlock()
	b.installed(heroesID)
	b.s.watchInstalls()
	b.settle()
	a = b.load().Find(heroesID)
	if a.Phase != PhasePlay || a.Target != "pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe" || len(a.Candidates) != 2 {
		t.Fatalf("after the added setup's run %+v", a)
	}

	// The next one has a folder of its own, and names its installer.
	b.want(b.do("POST", base, map[string]any{"files": []File{{"a.exe", 1}, {"b.msi", 1}}, "installer": "b.msi"}), 201, &x)
	if x.Adding.Folder != "added-2" || x.Adding.Installer != "added-2/b.msi" {
		t.Fatalf("second setup %+v", x.Adding)
	}
}

func TestAddSetupRefusals(t *testing.T) {
	b := newSvcBox(t)
	one := []File{{"setup.exe", 10}}
	add := func(id string, body map[string]any) *httptest.ResponseRecorder {
		return b.do("POST", "/apps/"+id+"/setup", body)
	}
	b.want(add("0123456789ab", map[string]any{"files": one}), 404, nil)
	b.want(add(folderID, map[string]any{"files": one}), 400, nil)
	for name, body := range map[string]map[string]any{
		"no files":     {"files": []File{}},
		"no installer": {"files": []File{{"readme.txt", 1}}},
		"an archive":   {"files": []File{{"setup.zip", 1}}},
		"a path up":    {"files": []File{{"../setup.exe", 1}}},
		"twice":        {"files": []File{{"setup.exe", 1}, {"SETUP.EXE", 1}}},
		"not its file": {"files": one, "installer": "other.exe"},
		"not runnable": {"files": []File{{"setup.exe", 1}, {"notes.txt", 1}}, "installer": "notes.txt"},
	} {
		if w := add(heroesID, body); w.Code != 400 {
			t.Errorf("%s: %d %s, want 400", name, w.Code, w.Body)
		}
	}
	if a := b.load().Find(heroesID); a.Adding != nil {
		t.Fatalf("a refused setup was recorded: %+v", a.Adding)
	}

	b.mu.Lock()
	b.free = uint64(Reserve(true)) + 9
	b.mu.Unlock()
	var full map[string]any
	b.want(add(heroesID, map[string]any{"files": one}), 507, &full)
	if full["code"] != ErrNoSpace || full["need"] != float64(10) || full["free"] != float64(9) || full["disk"] != "/var" {
		t.Fatalf("no space: %v", full)
	}
	b.mu.Lock()
	b.free = 100 << 30
	b.mu.Unlock()

	// Its files' drive away, and a change of it under way.
	b.mount(false)
	b.reason(add(msiID, map[string]any{"files": one}), 409, CodeNotConnected)
	b.mount(true)
	b.s.mu.Lock()
	b.s.state(heroesID).op = "scan"
	b.s.mu.Unlock()
	b.reason(add(heroesID, map[string]any{"files": one}), 409, "busy")
	b.s.end(heroesID)

	// Two uploads at a time, an app's or a setup's.
	var x DocApp
	b.want(b.do("POST", "/apps", map[string]any{"name": "G", "source": "installer", "disk": "/var", "files": one}), 201, &x)
	b.reason(add(x.ID, map[string]any{"files": one}), 409, "not-ready")
	b.want(add(heroesID, map[string]any{"files": one}), 201, nil)
	b.reason(add(setupID, map[string]any{"files": one}), 409, "too-many")
	b.reason(b.do("POST", "/apps", map[string]any{"name": "H", "source": "exe", "disk": "/var", "files": []File{{"h.exe", 10}}}), 409, "too-many")
}

func TestCancelSetup(t *testing.T) {
	b := newSvcBox(t)
	root := b.app(heroesID).Root()
	base := "/apps/" + heroesID + "/setup"
	b.want(b.do("POST", base, map[string]any{"files": setupFiles}), 201, nil)
	b.want(b.do("PUT", base+"/files/0?offset=0", []byte("MZ")), 200, nil)
	b.want(b.do("PUT", base+"/files/1?offset=0", []byte("bin")), 200, nil)
	var x DocApp
	b.want(b.do("DELETE", base, nil), 200, &x)
	if x.Adding != nil || x.Phase != PhasePlay || x.Installer != "setup.exe" || len(x.Installers) != 1 {
		t.Fatalf("cancelled %+v", x)
	}
	if a := b.load().Find(heroesID); a.Adding != nil || len(a.Added) != 0 {
		t.Fatalf("recorded %+v", a)
	}
	if _, err := os.Stat(filepath.Join(root, "files/added-1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the cancelled setup's folder stays: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "files/setup.exe")); err != nil {
		t.Fatalf("the app's own files: %v", err)
	}
	b.reason(b.do("PUT", base+"/files/0?offset=2", []byte("ab")), 409, "no-setup")

	// A folder that could not be deleted keeps its name: the next setup
	// takes another.
	hookWrite(t, filepath.Join(root, "files/added-1/left.txt"), "x")
	b.want(b.do("POST", base, map[string]any{"files": setupFiles}), 201, &x)
	if x.Adding.Folder != "added-2" {
		t.Fatalf("the next setup is in %s", x.Adding.Folder)
	}
}

func TestCollectAbandonedSetup(t *testing.T) {
	b := newSvcBox(t)
	base := "/apps/" + heroesID + "/setup"
	b.want(b.do("POST", base, map[string]any{"files": setupFiles}), 201, nil)
	b.s.collect()
	if b.load().Find(heroesID).Adding == nil {
		t.Fatal("a fresh setup went")
	}
	b.s.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	b.s.collect()
	b.settle()
	a := b.load().Find(heroesID)
	if a == nil || a.Adding != nil {
		t.Fatalf("an abandoned setup: %+v", a)
	}
	if _, err := os.Stat(filepath.Join(a.Root(), "files/added-1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("its folder stays: %v", err)
	}
}

// vosd stopped between recording a setup and making its folders: they
// are made at the next start, and the upload goes on.
func TestRepairSetup(t *testing.T) {
	b := newSvcBox(t)
	root := b.app(heroesID).Root()
	base := "/apps/" + heroesID + "/setup"
	b.want(b.do("POST", base, map[string]any{"files": setupFiles}), 201, nil)
	hookMust(t, os.RemoveAll(filepath.Join(root, "files/added-1")))
	b.reason(b.do("PUT", base+"/files/0?offset=0", []byte("MZ")), 409, CodeFilesMissing)
	b.forget()
	b.s.repair()
	b.want(b.do("PUT", base+"/files/0?offset=0", []byte("MZab")), 200, nil)
	b.want(b.do("PUT", base+"/files/1?offset=0", []byte("bin")), 200, nil)
	// What it received is read from the drive after a restart.
	b.forget()
	if d := b.docApp(heroesID); d.Adding == nil || d.Adding.Received != 7 {
		t.Fatalf("after a restart %+v", d.Adding)
	}
	b.want(b.do("POST", base+"/finish", map[string]any{}), 200, nil)
}

// A split app's setup goes to its files drive, and counts there.
func TestAddSetupSplit(t *testing.T) {
	b := newSvcBox(t)
	_, froot := b.split()
	a := b.app(setupID)
	a.Phase, a.Target = PhasePlay, "pfx/drive_c/G/g.exe"
	b.save()
	base := "/apps/" + setupID + "/setup"
	b.want(b.do("POST", base, map[string]any{"files": []File{{"vc.exe", 2}}}), 201, nil)
	b.want(b.do("PUT", base+"/files/0?offset=0", []byte("MZ")), 200, nil)
	b.want(b.do("POST", base+"/finish", map[string]any{}), 200, nil)
	if got := hookRead(t, filepath.Join(froot, "files/added-1/vc.exe")); got != "MZ" {
		t.Fatalf("on the files drive: %q", got)
	}
	got := b.load().Find(setupID)
	if got.FilesUsed != a.FilesUsed+2 || got.Used != a.Used || got.Installer != "added-1/vc.exe" {
		t.Fatalf("recorded %+v", got)
	}
}

// An added setup's install run goes by its own files: the room they
// take, and no check of the app's.
func TestLaunchAddedSetup(t *testing.T) {
	b := newHookBox(t)
	a := b.app(setupID)
	a.Added = []File{{"added-1/vc.exe", 2}}
	a.Installers = append(a.Installers, "added-1/vc.exe")
	a.Installer = "added-1/vc.exe"
	a.Files[1].Size = 1 << 30
	a.Checked, a.Damaged = CheckedDamaged, []string{"setup (1)-1.bin"}
	b.save()
	root := a.Root()
	hookWrite(t, filepath.Join(root, "files/added-1/vc.exe"), "MZ")
	hookFree = func(string) (uint64, error) { return uint64(Reserve(true)) + 2, nil }
	l, err := b.start(setupID, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Argv[len(l.Argv)-1]; got != hookDos(root)+`\files\added-1\vc.exe` {
		t.Fatalf("runs %q", got)
	}
	if l.Dir != root+"/files/added-1" {
		t.Errorf("dir %q", l.Dir)
	}
	hookMust(t, os.Remove(filepath.Join(root, InstallingRel)))
	hookFree = func(string) (uint64, error) { return uint64(Reserve(true)) + 1, nil }
	if _, err := b.start(setupID, true); refusalOf(err) != CodeNoSpace {
		t.Fatalf("%v, want %s", err, CodeNoSpace)
	}
	// The app's own installer still waits for its files.
	hookFree = func(string) (uint64, error) { return 1 << 40, nil }
	a.Installer = "setup (1).exe"
	b.save()
	if _, err := b.start(setupID, true); refusalOf(err) != CodeDamaged {
		t.Fatalf("%v, want %s", err, CodeDamaged)
	}
}

func TestCheckAdded(t *testing.T) {
	base := func() *App {
		return &App{ID: heroesID, Key: heroesID, Name: "G", Kind: KindWindows, Source: SourceInstaller,
			Disk: gamedrive.SystemDisk, FilesDisk: gamedrive.SystemDisk, Files: []File{{"setup.exe", 2}}, Installer: "setup.exe",
			Installers: []string{"setup.exe"}, State: StateReady, Phase: PhasePlay, Checked: CheckedUnchecked,
			Damaged: []string{}, Args: []string{}, Candidates: []Candidate{}, Created: "2026-12-03T10:00:00Z"}
	}
	adding := func(files ...File) *Adding {
		return &Adding{Files: files, Installer: files[0].Path, Created: "2026-12-04T10:00:00Z"}
	}
	for name, tc := range map[string]struct {
		change func(a *App)
		ok     bool
	}{
		"none":             {func(*App) {}, true},
		"added":            {func(a *App) { a.Added = []File{{"added-1/a.exe", 1}, {"added-2/b.exe", 1}} }, true},
		"added and adding": {func(a *App) { a.Added = []File{{"added-1/a.exe", 1}}; a.Adding = adding(File{"added-2/b.exe", 1}) }, true},
		"its installer added": {func(a *App) {
			a.Added = []File{{"added-1/a.exe", 1}}
			a.Installers = append(a.Installers, "added-1/a.exe")
		}, true},
		"at the top":     {func(a *App) { a.Added = []File{{"a.exe", 1}} }, false},
		"another folder": {func(a *App) { a.Added = []File{{"extra/a.exe", 1}} }, false},
		"added-0":        {func(a *App) { a.Added = []File{{"added-0/a.exe", 1}} }, false},
		"added-1000":     {func(a *App) { a.Added = []File{{"added-1000/a.exe", 1}} }, false},
		"twice":          {func(a *App) { a.Added = []File{{"added-1/a.exe", 1}, {"added-1/A.EXE", 1}} }, false},
		"adding in a used folder": {func(a *App) {
			a.Added = []File{{"added-1/a.exe", 1}}
			a.Adding = adding(File{"added-1/b.exe", 1})
		}, false},
		"adding in two folders": {func(a *App) { a.Adding = adding(File{"added-1/a.exe", 1}, File{"added-2/b.exe", 1}) }, false},
		"adding no installer":   {func(a *App) { a.Adding = adding(File{"added-1/a.txt", 1}) }, false},
		"adding while failed": {func(a *App) {
			a.State, a.Error = StateFailed, ErrScanFailed
			a.Adding = adding(File{"added-1/a.exe", 1})
		}, false},
		"adding without a time": {func(a *App) { a.Adding = adding(File{"added-1/a.exe", 1}); a.Adding.Created = "" }, false},
		"its own file in an added folder": {func(a *App) {
			a.Files = append(a.Files, File{"Added-1/x.bin", 1})
			a.Added = []File{{"added-1/a.exe", 1}}
		}, false},
		"a portable app": {func(a *App) {
			a.Source, a.Files, a.Installer, a.Installers = SourceExe, []File{{"g.exe", 1}}, "", []string{}
			a.Added = []File{{"added-1/a.exe", 1}}
		}, false},
		"an installer in no file": {func(a *App) { a.Installers = append(a.Installers, "added-1/a.exe") }, false},
	} {
		a := base()
		tc.change(a)
		if err := a.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want ok %v", name, err, tc.ok)
		}
	}
	// What a record with them holds comes back as it went.
	a := base()
	a.Added = []File{{"added-1/a.exe", 1}}
	a.Adding = adding(File{"added-2/b.exe", 1})
	r := &Record{Schema: Schema, Apps: []*App{a}}
	enc, err := Encode(r)
	hookMust(t, err)
	back, err := Decode(enc)
	hookMust(t, err)
	if got := back.Apps[0]; !slices.Equal(got.Added, a.Added) || got.Adding == nil || got.Adding.Installer != "added-2/b.exe" {
		t.Fatalf("decoded %+v", got)
	}
	c := a.Clone()
	c.Adding.Files[0].Size, c.Added[0].Size = 9, 9
	if a.Adding.Files[0].Size != 1 || a.Added[0].Size != 1 {
		t.Fatal("a clone shares its added files")
	}
}
