package steamprep

import (
	"testing"

	"github.com/jasperaelvoet/vaporos/internal/storage/steam"
)

// The apps' shortcuts (owner apps, docs/CONTRACTS.md "Apps"): vosd lists
// them all when it can (complete), so one that is not listed goes,
// though listing any other names apps and owners always holds it.

const appsOwner = "apps"

func appShortcut(key, name string) Shortcut {
	root := "/var/home/vapor/.local/share/vaporos/apps/" + key
	return Shortcut{Owner: appsOwner, Key: key, Name: name, Exe: root + "/.vaporos/start", StartDir: root, CompatTool: tool}
}

// withApps is proton with the apps' shortcuts, apps among the owners and,
// when complete, in complete.
func withApps(complete bool, apps ...Shortcut) Desired {
	d := proton()
	d.Set = theSet
	d.Shortcuts = apps
	d.Owners = []string{appsOwner, "proton"}
	if complete {
		d.Complete = []string{appsOwner}
	}
	return d
}

func (b *box) appTile(acct uint32, key string) (steam.Shortcut, bool) {
	for _, s := range b.shortcuts(acct) {
		if o, k, ok := steam.ShortcutRef(s.LaunchOptions); ok && o == appsOwner && k == key {
			return s, true
		}
	}
	return steam.Shortcut{}, false
}

var (
	heroes = appShortcut("aq3x7kd2mwp", "Heroes of Might and Magic 3")
	tiny   = appShortcut("bz7tq2rkxva-1", "Tiny Game")
)

func TestCompleteRemovesAnUnlistedApp(t *testing.T) {
	b := newBox(t)
	b.desireExact(withApps(true, heroes, tiny))
	b.run(false)
	for _, sc := range []Shortcut{heroes, tiny} {
		got, ok := b.appTile(acctA, sc.Key)
		if !ok || got.AppID != steam.ShortcutAppID(appsOwner, sc.Key) ||
			got.LaunchOptions != "/usr/bin/vos ext launch --shortcut apps/"+sc.Key+" %command%" {
			t.Fatalf("%s: %+v %v", sc.Key, got, ok)
		}
		if m, _ := b.mapping(got.AppID); m != oursApp {
			t.Errorf("%s mapping %+v", sc.Key, m)
		}
	}

	// Heroes is removed: its tile, record and mapping go, Tiny's stay.
	b.desireExact(withApps(true, tiny))
	b.run(false)
	if got, ok := b.appTile(acctA, heroes.Key); ok {
		t.Fatalf("removed app's tile stays: %+v", got)
	}
	if _, ok := b.appTile(acctA, tiny.Key); !ok {
		t.Fatal("the other app's tile went")
	}
	heroesApp := steam.ShortcutAppID(appsOwner, heroes.Key)
	if _, ok := b.mapping(heroesApp); ok {
		t.Error("removed app's mapping stays")
	}
	if ss := b.state().Shortcuts["52079950"]["apps/"+heroes.Key]; ss != nil {
		t.Errorf("removed app's record stays: %+v", ss)
	}
	if m, _ := b.mapping(steam.ShortcutAppID(appsOwner, tiny.Key)); m != oursApp {
		t.Errorf("the other app's mapping %+v", m)
	}
}

// Without complete (no CachyOS Proton, apps.json unreadable) vosd lists
// no app: every tile stays with its record and mapping, since owners
// holds apps.
func TestNotCompleteKeepsTheApps(t *testing.T) {
	b := newBox(t)
	b.desireExact(withApps(true, heroes, tiny))
	b.run(false)
	vdf := b.steamFile("userdata/52079950/config/shortcuts.vdf")

	d := withApps(false)
	d.DefaultCompatTool = ""
	b.desireExact(d)
	b.run(false)
	if got := b.steamFile("userdata/52079950/config/shortcuts.vdf"); string(got) != string(vdf) {
		t.Error("shortcuts.vdf changed")
	}
	for _, sc := range []Shortcut{heroes, tiny} {
		app := steam.ShortcutAppID(appsOwner, sc.Key)
		if m, _ := b.mapping(app); m != oursApp {
			t.Errorf("%s mapping %+v", sc.Key, m)
		}
		if ss := b.state().Shortcuts["52079950"]["apps/"+sc.Key]; ss == nil || ss.Deleted {
			t.Errorf("%s record %+v", sc.Key, ss)
		}
	}
}

// A tile the person deleted in Steam stays deleted, its record kept, also
// once the app is gone from a complete list.
func TestCompleteKeepsDeletedRecords(t *testing.T) {
	b := newBox(t)
	b.desireExact(withApps(true, heroes, tiny))
	b.run(false)
	b.edit("userdata/52079950/config/shortcuts.vdf", func(d []byte) []byte {
		list, err := steam.ParseShortcuts(d)
		b.check(err)
		out := list[:0]
		for _, s := range list {
			if o, k, ok := steam.ShortcutRef(s.LaunchOptions); !ok || o != appsOwner || k != heroes.Key {
				out = append(out, s)
			}
		}
		data, err := steam.MarshalShortcuts(out)
		b.check(err)
		return data
	})
	b.run(false)
	if ss := b.state().Shortcuts["52079950"]["apps/"+heroes.Key]; ss == nil || !ss.Deleted {
		t.Fatalf("record %+v", ss)
	}
	b.desireExact(withApps(true, tiny))
	b.run(false)
	if ss := b.state().Shortcuts["52079950"]["apps/"+heroes.Key]; ss == nil || !ss.Deleted {
		t.Errorf("deleted record dropped: %+v", ss)
	}
	b.desireExact(withApps(true, heroes, tiny))
	b.run(false)
	if got, ok := b.appTile(acctA, heroes.Key); ok {
		t.Errorf("deleted tile added again: %+v", got)
	}
}

// A boot without extensions says nothing about what stays, complete or
// not.
func TestCompleteOnABootWithoutExtensions(t *testing.T) {
	b := newBox(t)
	b.desireExact(withApps(true, heroes, tiny))
	b.run(false)
	vdf := b.steamFile("userdata/52079950/config/shortcuts.vdf")

	b.bootWithoutExtensions("cmdline")
	d := Desired{Dispatcher: true, Owners: []string{appsOwner}, Complete: []string{appsOwner}}
	b.desireExact(d)
	b.run(false)
	if got := b.steamFile("userdata/52079950/config/shortcuts.vdf"); string(got) != string(vdf) {
		t.Error("shortcuts.vdf changed")
	}
}

func TestKeepsCompleteOverridesNamed(t *testing.T) {
	d, err := parseDesired([]byte(`{"shortcuts":[{"owner":"apps","key":"aq3x7kd2mwp","name":"A","exe":"/a","start_dir":"/"}],
		"owners":["apps","proton"],"complete":["apps","Bad Owner"]}`), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	if d.keeps("apps") || !d.keeps("proton") || !d.names("apps") {
		t.Errorf("keeps apps %v, proton %v", d.keeps("apps"), d.keeps("proton"))
	}
	d, _ = parseDesired([]byte(`{"owners":null,"complete":["apps"]}`), func(string, ...any) {})
	if d.keeps("apps") || !d.keeps("star-citizen") {
		t.Error("complete does not override unknown owners")
	}
	d, _ = parseDesired([]byte(`{"owners":["apps"]}`), func(string, ...any) {})
	if !d.keeps("apps") {
		t.Error("an older vosd's steam.json without complete removes apps")
	}
}
