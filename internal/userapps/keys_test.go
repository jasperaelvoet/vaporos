package userapps

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/storage/steam"
)

func TestNewID(t *testing.T) {
	r := &Record{}
	id, err := NewID(r, nil)
	if err != nil || !ValidID(id) {
		t.Fatalf("NewID = %q, %v", id, err)
	}
	// Ten zero bytes give "aaaaaaaaaaa"; taken, the next draw is used.
	zeros := bytes.Repeat([]byte{0}, 10)
	ones := bytes.Repeat([]byte{1}, 10)
	for _, taken := range []*Record{
		{Apps: []*App{{ID: "aaaaaaaaaaa", Key: "aaaaaaaaaaa"}}},
		{Leftovers: []Leftover{{ID: "aaaaaaaaaaa"}}},
		{Retired: []string{"apps/aaaaaaaaaaa-7"}},
	} {
		id, err := NewID(taken, bytes.NewReader(append(zeros, ones...)))
		if err != nil || id != "abbbbbbbbbb" {
			t.Errorf("NewID with %+v = %q, %v", taken, id, err)
		}
	}
	if _, err := NewID(&Record{Apps: []*App{{ID: "aaaaaaaaaaa"}}}, bytes.NewReader(zeros)); err == nil {
		t.Error("NewID without randomness gave an id")
	}
}

func TestChooseKey(t *testing.T) {
	const id = "aq3x7kd2mwp"
	r := &Record{}
	if k, err := ChooseKey(r, id, nil); err != nil || k != id {
		t.Fatalf("first key %q, %v", k, err)
	}
	// Add to Steam again: the old key is retired first.
	r.Apps = []*App{{ID: id, Key: id}}
	r.Retire(id)
	if k, _ := ChooseKey(r, id, nil); k != id+"-1" {
		t.Errorf("readd key %q", k)
	}
	r.Retire(id + "-1")
	r.Retire(id + "-3")
	taken := map[uint32]bool{AppID(id + "-2"): true}
	if k, _ := ChooseKey(r, id, taken); k != id+"-4" {
		t.Errorf("key past collisions %q", k)
	}
	// A new app whose first key's app id Steam already has.
	const other = "az7tq2rkxva"
	if k, _ := ChooseKey(r, other, map[uint32]bool{AppID(other): true}); k != other+"-1" {
		t.Errorf("collision with Steam: %q", k)
	}

	full := map[uint32]bool{AppID(id): true}
	for n := 1; n <= MaxKeyN; n++ {
		full[AppID(id+"-"+itoa(n))] = true
	}
	if _, err := ChooseKey(&Record{}, id, full); !errors.Is(err, ErrNoKey) {
		t.Errorf("ChooseKey with every key taken = %v", err)
	}
	if _, err := ChooseKey(r, "bad", nil); err == nil {
		t.Error("ChooseKey took a bad id")
	}
}

func TestChooseKeyOtherAppsIDs(t *testing.T) {
	// Another app's key is never this app's, nor is its app id.
	const id = "aq3x7kd2mwp"
	r := &Record{Apps: []*App{{ID: "az7tq2rkxva", Key: id + "-1"}}}
	if k, _ := ChooseKey(r, id, nil); k != id {
		t.Errorf("got %q", k)
	}
	r.Retire(id)
	if k, _ := ChooseKey(r, id, nil); k != id+"-2" {
		t.Errorf("got %q, want the next after another app's key", k)
	}
}

func TestSteamAppIDs(t *testing.T) {
	home := t.TempDir()
	old := config.GamerHome
	t.Cleanup(func() { config.GamerHome = old })
	config.GamerHome = home

	if got := SteamAppIDs(); len(got) != 0 {
		t.Errorf("empty home: %v", got)
	}

	write := func(rel string, b []byte) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(config.ExtGamerStateFile, []byte(`{"accounts":["12"],"shortcuts":{"12":{"apps/x":{"appid":-1000,"gameid":"1"},"ext/y":{"appid":2147483649,"deleted":true}}}}`))
	vdf, err := steam.MarshalShortcuts([]steam.Shortcut{steam.NewShortcut(0x80000123, "Mine", "/x", "/", "")})
	if err != nil {
		t.Fatal(err)
	}
	write(".local/share/Steam/userdata/12/config/shortcuts.vdf", vdf)
	write(".local/share/Steam/userdata/34/config/shortcuts.vdf", []byte("garbage"))
	write(".local/share/Steam/userdata/anonymous/config/shortcuts.vdf", vdf[:0])
	if err := os.MkdirAll(filepath.Join(home, ".local/share/Steam/userdata/56/config"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := SteamAppIDs()
	neg := int64(-1000)
	want := map[uint32]bool{uint32(neg): true, 2147483649: true, 0x80000123: true}
	if len(got) != len(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Errorf("%#x missing from %v", id, got)
		}
	}

	// A planted symlink is never followed.
	if err := os.Remove(filepath.Join(home, ".local/share/Steam/userdata/12/config/shortcuts.vdf")); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "s.vdf")
	if err := os.WriteFile(elsewhere, vdf, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, ".local/share/Steam/userdata/12/config/shortcuts.vdf")); err != nil {
		t.Fatal(err)
	}
	if SteamAppIDs()[0x80000123] {
		t.Error("SteamAppIDs followed a symlink")
	}
}
