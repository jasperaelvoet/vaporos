package extensions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions/store"
)

// withUserShortcuts sets the apps' provider for the test.
func withUserShortcuts(t *testing.T, list []SteamShortcut, complete bool) {
	t.Helper()
	userShortcutsMu.Lock()
	old := userShortcuts
	userShortcutsMu.Unlock()
	t.Cleanup(func() {
		userShortcutsMu.Lock()
		userShortcuts = old
		userShortcutsMu.Unlock()
	})
	(&Service{}).SetUserShortcuts(func() ([]SteamShortcut, bool) { return slices.Clone(list), complete })
}

const appsRoot = "/var/home/vapor/.local/share/vaporos/apps/"

func userApp(key, name string) SteamShortcut {
	return SteamShortcut{Key: key, Name: name, Exe: appsRoot + key + "/.vaporos/start", StartDir: appsRoot + key}
}

func listedApp(key, name string) SteamShortcut {
	sc := userApp(key, name)
	sc.Owner, sc.CompatTool = BuiltinAppsOwner, "proton-cachyos-slr"
	return sc
}

func TestValidShortcutOwner(t *testing.T) {
	for id, want := range map[string]bool{"apps": true, "star-citizen": true, "skip-once": false, "Apps": false, "": false} {
		if got := ValidShortcutOwner(id); got != want {
			t.Errorf("%q: %v", id, got)
		}
	}
}

// The apps' shortcuts come after the extensions', in Apps' order, with the
// default tool, and only those prepare would take; complete names apps
// only when apps.json was read and the default tool is installed.
func TestAppShortcutsInSteamJSON(t *testing.T) {
	steamBox(t)
	bad := []SteamShortcut{
		userApp("Bad Key", "x"),
		userApp("cz", strings.Repeat("é", 65)), // 130 bytes
		userApp("dz", "tab\tname"),
		{Key: "ez", Name: "relative", Exe: "start", StartDir: appsRoot + "ez"},
		{Key: "fz", Name: "quote", Exe: appsRoot + `f"z/.vaporos/start`, StartDir: appsRoot + "fz"},
		{Key: "gz", Name: "unclean", Exe: appsRoot + "gz/../x", StartDir: appsRoot + "gz"},
		userApp("bz7tq2rkxva", "Z listed twice"),
	}
	list := append([]SteamShortcut{userApp("bz7tq2rkxva", "Tiny Game"), userApp("aq3x7kd2mwp-1", "Heroes of Might and Magic 3")}, bad...)
	withUserShortcuts(t, list, true)
	d := loadDesired(t)
	want := []SteamShortcut{listedApp("bz7tq2rkxva", "Tiny Game"), listedApp("aq3x7kd2mwp-1", "Heroes of Might and Magic 3")}
	if len(d.Shortcuts) != 3 || d.Shortcuts[0].Owner != "star-citizen" || !reflect.DeepEqual(d.Shortcuts[1:], want) {
		t.Fatalf("shortcuts %+v", d.Shortcuts)
	}
	if !slices.Equal(d.Complete, []string{"apps"}) || !slices.Contains(d.Owners, "apps") {
		t.Errorf("complete %q, owners %q", d.Complete, d.Owners)
	}
	b1, err := marshalSteamDesired(d)
	must(t, err)

	// The same apps again: the same bytes. Apps' order stays, so a new app
	// never takes an older one's place (and Moonlight name).
	withUserShortcuts(t, list, true)
	b2, err := marshalSteamDesired(loadDesired(t))
	must(t, err)
	if string(b1) != string(b2) {
		t.Errorf("bytes differ:\n%s\n%s", b1, b2)
	}
	// A new app of the same name whose key sorts first comes after them.
	withUserShortcuts(t, append(slices.Clone(list), userApp("ab2cd3ef4gh", "Tiny Game")), true)
	if d := loadDesired(t); len(d.Shortcuts) != 4 || d.Shortcuts[1].Key != "bz7tq2rkxva" || d.Shortcuts[3].Key != "ab2cd3ef4gh" {
		t.Errorf("order %+v", d.Shortcuts)
	}

	// apps.json could not be read: what is listed is not all of them.
	withUserShortcuts(t, nil, false)
	if d := loadDesired(t); len(d.Shortcuts) != 1 || len(d.Complete) != 0 || d.Complete == nil || !slices.Contains(d.Owners, "apps") {
		t.Errorf("unread: %+v", d)
	}
	// No apps at all is complete too: prepare then removes every tile.
	withUserShortcuts(t, nil, true)
	if d := loadDesired(t); len(d.Shortcuts) != 1 || !slices.Equal(d.Complete, []string{"apps"}) {
		t.Errorf("no apps: %+v", d)
	}
	// Without CachyOS Proton no app is listed and apps is not complete, so
	// prepare keeps the tiles and their mappings.
	withUserShortcuts(t, list, true)
	must(t, os.RemoveAll(config.CompatToolsDir))
	if d := loadDesired(t); len(d.Shortcuts) != 1 || len(d.Complete) != 0 || !slices.Contains(d.Owners, "apps") {
		t.Errorf("no tool: %+v", d)
	}
}

func TestAppShortcutsWithoutProvider(t *testing.T) {
	steamBox(t)
	withUserShortcuts(t, nil, false)
	userShortcuts = nil
	if d := loadDesired(t); len(d.Shortcuts) != 1 || d.Complete == nil || len(d.Complete) != 0 {
		t.Errorf("%+v", d)
	}
}

// A person's change in Apps asks for the restart as theirs.
func TestSyncSteamForUser(t *testing.T) {
	e, _ := steamBox(t)
	s, _ := e.service()
	type req struct {
		reason string
		user   bool
	}
	var got []req
	s.SetSteamRestarter(func(reason string, user bool) { got = append(got, req{reason, user}) })
	withUserShortcuts(t, nil, true)
	_, err := s.SyncSteam()
	must(t, err)
	withUserShortcuts(t, []SteamShortcut{userApp("aq3x7kd2mwp", "Heroes")}, true)
	if changed, err := s.SyncSteamFor("an app was added", true); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	// Nothing changed: nothing written, no restart.
	if changed, err := s.SyncSteamFor("an app was renamed", true); err != nil || changed {
		t.Fatalf("%v %v", changed, err)
	}
	want := []req{{"what the extensions set in Steam changed", false}, {"an app was added", true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("restarts %+v", got)
	}
	d, err := readSteamDesired()
	must(t, err)
	if len(d.Shortcuts) != 2 || d.Shortcuts[1].Owner != "apps" || !slices.Equal(d.Complete, []string{"apps"}) {
		t.Errorf("steam.json %+v", d)
	}
}

// A person's change another sync wrote first still restarts Steam as
// theirs: the pending request is promoted, and no second one is asked.
func TestSyncSteamForPromotes(t *testing.T) {
	e, _ := steamBox(t)
	s, _ := e.service()
	var restarts []bool
	promoted := 0
	s.SetSteamRestarter(func(_ string, user bool) { restarts = append(restarts, user) })
	s.SetSteamPromoter(func() { promoted++ })
	withUserShortcuts(t, nil, true)
	_, err := s.SyncSteam()
	must(t, err)
	withUserShortcuts(t, []SteamShortcut{userApp("aq3x7kd2mwp", "Heroes")}, true)
	// The minute's sync picks up the new tile first, as vosd's.
	_, err = s.SyncSteam()
	must(t, err)
	if changed, err := s.SyncSteamFor("an app was added", true); err != nil || changed {
		t.Fatalf("%v %v", changed, err)
	}
	if !slices.Equal(restarts, []bool{false, false}) || promoted != 1 {
		t.Fatalf("restarts %v, promoted %d", restarts, promoted)
	}

	// A person's sync that fails leaves their flag for the next sync.
	withUserShortcuts(t, []SteamShortcut{userApp("aq3x7kd2mwp", "Heroes 2")}, true)
	saved := config.ExtSteamPath()
	must(t, os.Rename(saved, saved+".bak"))
	must(t, os.MkdirAll(saved, 0o755)) // steam.json can be neither read nor written
	if _, err := s.SyncSteamFor("an app was renamed", true); err == nil {
		t.Fatal("wrote over a folder")
	}
	must(t, os.RemoveAll(saved))
	must(t, os.Rename(saved+".bak", saved))
	if changed, err := s.SyncSteam(); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if !slices.Equal(restarts, []bool{false, false, true}) {
		t.Fatalf("restarts %v", restarts)
	}
}

// A steam.json from before `complete` existed is no change for Steam: an
// update to this release restarts nothing on its own.
func TestSteamJSONWithoutComplete(t *testing.T) {
	e, _ := steamBox(t)
	s, _ := e.service()
	var restarts int
	s.SetSteamRestarter(func(string, bool) { restarts++ })
	withUserShortcuts(t, nil, true)
	_, err := s.SyncSteam()
	must(t, err)
	d, err := readSteamDesired()
	must(t, err)
	d.Complete, d.Owners = nil, slices.DeleteFunc(slices.Clone(d.Owners), func(o string) bool { return o == "apps" })
	b, err := marshalSteamDesired(*d)
	must(t, err)
	writeFile(t, config.ExtSteamPath(), string(b))
	if changed, err := s.SyncSteam(); err != nil || !changed || restarts != 1 {
		t.Fatalf("over an older steam.json: %v %v, restarts %d", changed, err, restarts)
	}
	// complete changing later still asks for one.
	withUserShortcuts(t, nil, false)
	if changed, err := s.SyncSteam(); err != nil || !changed || restarts != 2 {
		t.Fatalf("complete changed: %v %v, restarts %d", changed, err, restarts)
	}
}

func TestParseLaunchBuiltinOwner(t *testing.T) {
	l, err := parseLaunch([]string{"--shortcut", "apps/aq3x7kd2mwp-1", "/proton", "waitforexitandrun", "/x/.vaporos/start"})
	if err != nil || l.shortcut != "apps" || l.key != "aq3x7kd2mwp-1" || len(l.argv) != 3 {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := parseLaunch([]string{"--shortcut", "skip-once/x", "/g"}); err == nil {
		t.Error("a reserved word that is no owner parsed")
	}
}

// fakeChdir records the folders the dispatcher enters.
func fakeChdir(t *testing.T, fail error) *[]string {
	t.Helper()
	var dirs []string
	old := chdir
	t.Cleanup(func() { chdir = old })
	chdir = func(dir string) error {
		dirs = append(dirs, dir)
		return fail
	}
	return &dirs
}

const appKey = "aq3x7kd2mwp"

var appArgv = []string{"/usr/share/steam/compatibilitytools.d/proton-cachyos-slr/proton", "waitforexitandrun", appsRoot + appKey + "/.vaporos/start"}

// appsBox is dispatchBox on a boot that mounted no extension, with an
// app's shortcut in steam.json.
func appsBox(t *testing.T) (*env, *[]execCall, *[]string) {
	t.Helper()
	e, calls, hooks := dispatchBox(t)
	e.report(store.BootReport{Mode: store.ModeOff, Reason: store.ReasonSkipOnce})
	writeSteamJSON(t, SteamDesired{Set: "", Dispatcher: true, Shortcuts: []SteamShortcut{listedApp(appKey, "Heroes")}})
	return e, calls, hooks
}

// The built-in owner's hook runs without an extension mounted, also
// without a boot report, and the command starts in the folder it names.
func TestDispatchBuiltinOwner(t *testing.T) {
	_, calls, hooks := appsBox(t)
	dirs := fakeChdir(t, nil)
	var got *Launch
	withHelper(t, "apps", testHelper{id: "apps", calls: hooks, hook: func(_ context.Context, l *Launch) error {
		got = l
		l.Argv = append(slices.Clone(l.Argv[:2]), appsRoot+appKey+"/pfx/drive_c/Games/H3/HEROES3.exe", "-windowed")
		l.Env = append(l.Env, "STEAM_COMPAT_DATA_PATH="+appsRoot+appKey)
		l.Dir = appsRoot + appKey + "/pfx/drive_c/Games/H3"
		return nil
	}})
	if rc, msg := runLaunch(append([]string{"--shortcut", "apps/" + appKey}, appArgv...)...); rc != 1 || len(*calls) != 1 {
		t.Fatalf("exit %d, calls %d: %s", rc, len(*calls), msg)
	}
	if got.Shortcut != "apps/"+appKey || !slices.Equal(*hooks, []string{"apps"}) {
		t.Errorf("launch %+v, hooks %q", got, *hooks)
	}
	c := (*calls)[0]
	if c.path != appArgv[0] || c.argv[2] != appsRoot+appKey+"/pfx/drive_c/Games/H3/HEROES3.exe" || c.argv[3] != "-windowed" ||
		!slices.Contains(c.env, "STEAM_COMPAT_DATA_PATH="+appsRoot+appKey) {
		t.Errorf("exec %+v", c)
	}
	if !slices.Equal(*dirs, []string{appsRoot + appKey + "/pfx/drive_c/Games/H3"}) {
		t.Errorf("chdir %q", *dirs)
	}

	// By its game id, with no boot report at all.
	must(t, os.Remove(config.ExtBootPath()))
	t.Setenv("SteamGameId", itoa(ShortcutGameID(ShortcutAppID("apps", appKey))))
	*hooks = nil
	if rc, msg := runLaunch(appArgv...); rc != 1 || len(*calls) != 2 || !slices.Equal(*hooks, []string{"apps"}) {
		t.Fatalf("exit %d, calls %d, hooks %q: %s", rc, len(*calls), *hooks, msg)
	}
	if recs := launchMessages(t); len(recs) != 0 {
		t.Errorf("records %+v", recs)
	}
}

// Without a hook that names one, nothing changes folder.
func TestDispatchNoDir(t *testing.T) {
	_, calls, _ := dispatchBox(t)
	dirs := fakeChdir(t, nil)
	runLaunch("--app", "227300", "/games/ets2")
	if len(*calls) != 1 || len(*dirs) != 0 {
		t.Errorf("calls %d, chdir %q", len(*calls), *dirs)
	}
}

// A folder that is not absolute and clean is the hook's failure; one that
// cannot be entered fails like a command that cannot be run.
func TestDispatchBadDir(t *testing.T) {
	_, calls, _ := appsBox(t)
	dirs := fakeChdir(t, nil)
	for _, dir := range []string{"pfx/drive_c", appsRoot + appKey + "/../x", appsRoot + appKey + "/"} {
		withHelper(t, "apps", testHelper{id: "apps", hook: func(_ context.Context, l *Launch) error {
			l.Dir = dir
			return nil
		}})
		if rc, msg := runLaunch(append([]string{"--shortcut", "apps/" + appKey}, appArgv...)...); rc != 1 || len(*calls) != 0 || len(*dirs) != 0 ||
			!strings.Contains(msg, "apps: hook-failed") {
			t.Fatalf("%q: exit %d, calls %d, chdir %q: %s", dir, rc, len(*calls), *dirs, msg)
		}
		recs := launchMessages(t)
		if r := recs[len(recs)-1]; r.Code != codeHookFailed || r.ID != "apps" || r.Key != appKey {
			t.Errorf("%q: record %+v", dir, r)
		}
	}

	n := len(launchMessages(t))
	dirs = fakeChdir(t, errors.New("chdir: no such file or directory"))
	withHelper(t, "apps", testHelper{id: "apps", hook: func(_ context.Context, l *Launch) error {
		l.Dir = appsRoot + appKey + "/gone"
		return nil
	}})
	if rc, msg := runLaunch(append([]string{"--shortcut", "apps/" + appKey}, appArgv...)...); rc != 1 || len(*calls) != 0 ||
		len(*dirs) != 1 || !strings.Contains(msg, "no such file") {
		t.Fatalf("exit %d, calls %d, chdir %q: %s", rc, len(*calls), *dirs, msg)
	}
	if len(launchMessages(t)) != n {
		t.Error("a folder that cannot be entered left a record")
	}
}

// appWords words apps' codes by the app's key, as userapps does.
type appWords struct{ testHelper }

func (appWords) MessageText(code string) (string, bool) {
	if code == "not-ready" {
		return "This app is still uploading. Finish its upload in VaporOS first.", true
	}
	return "", false
}

func (appWords) MessageTextFor(code, key string) (string, bool) {
	if key != appKey {
		return "This app isn't in VaporOS any more. Its tile goes once Steam restarts.", true
	}
	switch code {
	case "not-ready":
		return "Heroes is still uploading. Finish its upload in VaporOS first.", true
	case codeHookFailed:
		return "Heroes couldn't start. Try again.", true
	}
	return "", false
}

// A refusal of the built-in owner's hook is recorded with the shortcut's
// key, and vosd words it by that key.
func TestBuiltinOwnerRefusal(t *testing.T) {
	e, calls, _ := appsBox(t)
	s, _ := e.service()
	got := capture(s)
	withHelper(t, "apps", appWords{testHelper{id: "apps", hook: func(context.Context, *Launch) error {
		return Refuse("not-ready", errors.New("state receiving"))
	}}})
	if rc, msg := runLaunch(append([]string{"--shortcut", "apps/" + appKey}, appArgv...)...); rc != 1 || len(*calls) != 0 ||
		!strings.Contains(msg, "apps: not-ready: not-ready: state receiving") {
		t.Fatalf("exit %d, calls %d: %s", rc, len(*calls), msg)
	}
	recs := launchMessages(t)
	if len(recs) != 1 || recs[0] != (launchRecord{Code: "not-ready", ID: "apps", Key: appKey, Detail: "not-ready: state receiving"}) {
		t.Fatalf("records %+v", recs)
	}
	time.Sleep(time.Microsecond)
	dir := filepath.Join(config.GamerRuntimeDir, messagesRel)
	writeFile(t, filepath.Join(dir, "100.json"), `{"code":"hook-failed","id":"apps","key":"`+appKey+`","detail":"x"}`)
	writeFile(t, filepath.Join(dir, "101.json"), `{"code":"not-ready","id":"apps","key":"bz7tq2rkxva","detail":"x"}`)
	writeFile(t, filepath.Join(dir, "102.json"), `{"code":"not-ready","id":"apps","key":"../x","detail":"x"}`)
	writeFile(t, filepath.Join(dir, "103.json"), `{"code":"not-ready","id":"apps2","key":"`+appKey+`","detail":"x"}`)
	s.pollMessages()
	var texts []string
	for _, p := range *got {
		texts = append(texts, p.data["text"].(string))
	}
	want := []string{
		"Heroes couldn't start. Try again.",
		"This app isn't in VaporOS any more. Its tile goes once Steam restarts.",
		"Heroes is still uploading. Finish its upload in VaporOS first.",
	}
	if !slices.Equal(texts, want) {
		t.Fatalf("texts %q", texts)
	}
	if WriteMessage("apps", "not-ready", "") != nil {
		t.Error("the built-in owner cannot leave a message")
	}
}

// The apps' tiles get Moonlight entries once prepare recorded their game
// ids.
func TestSunshineAppsListsApps(t *testing.T) {
	steamBox(t)
	withUserShortcuts(t, []SteamShortcut{userApp("bz7tq2rkxva", "Tiny Game"), userApp(appKey, "Heroes")}, true)
	heroes := ShortcutGameID(ShortcutAppID("apps", appKey))
	writePrepareState(t, prepareState{Accounts: []string{acctFan}, Shortcuts: map[string]map[string]preparedShortcut{
		acctFan: {"apps/" + appKey: {AppID: int64(int32(uint32(heroes >> 32))), GameID: itoa(heroes)}},
	}})
	want := []SunshineApp{{Name: "Heroes", Detached: []string{"/usr/bin/vos session launch steam://rungameid/" + itoa(heroes)}}}
	if got := SunshineApps(); !reflect.DeepEqual(got, want) {
		t.Fatalf("apps %+v\nwant %+v", got, want)
	}
}
