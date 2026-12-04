package userapps

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// fakeBox is a PC with the system drive at root and the game drives
// SATA1TB (ext4) and USB (exfat) under <root>/var/mnt.
type fakeBox struct {
	root string
	ms   []gamedrive.Mount
}

func newFakeBox(t *testing.T) *fakeBox {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mi, by, mnt, home := gamedrive.MountInfoPath, gamedrive.ByUUIDDir, gamedrive.MntBase, config.GamerHome
	t.Cleanup(func() {
		gamedrive.MountInfoPath, gamedrive.ByUUIDDir, gamedrive.MntBase, config.GamerHome = mi, by, mnt, home
	})
	gamedrive.MntBase = filepath.Join(root, "var/mnt")
	gamedrive.ByUUIDDir = filepath.Join(root, "dev/disk/by-uuid")
	config.GamerHome = filepath.Join(root, "var/home/vapor")
	for _, d := range []string{gamedrive.ByUUIDDir, config.GamerHome, filepath.Join(gamedrive.MntBase, "SATA1TB"), filepath.Join(gamedrive.MntBase, "USB")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dev := range []string{"sdb1", "sdc1"} {
		if err := os.WriteFile(filepath.Join(root, "dev", dev), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../../sdb1", filepath.Join(gamedrive.ByUUIDDir, testUUID)); err != nil {
		t.Fatal(err)
	}
	return &fakeBox{root: root, ms: []gamedrive.Mount{
		{Point: root, FSType: "ext4", Source: filepath.Join(root, "dev/nvme0n1p4")},
		{Point: filepath.Join(gamedrive.MntBase, "SATA1TB"), FSType: "ext4", Source: filepath.Join(root, "dev/sdb1")},
		{Point: filepath.Join(gamedrive.MntBase, "USB"), FSType: "exfat", Source: filepath.Join(root, "dev/sdc1")},
	}}
}

func TestPlaceFor(t *testing.T) {
	newFakeBox(t)
	const id = "aq3x7kd2mwp"
	p, err := PlaceFor("/var", id)
	if err != nil || !p.System || p.Dir() != filepath.Join(config.GamerHome, ".local/share/vaporos/apps", id) {
		t.Fatalf("system: %+v, %v", p, err)
	}
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	p, err = PlaceFor(game, id)
	if err != nil || p.System || p.Dir() != filepath.Join(game, "VaporOS/apps", id) || p.Name != "SATA1TB" {
		t.Fatalf("game: %+v, %v", p, err)
	}
	for _, disk := range []string{"", "/home", filepath.Join(gamedrive.MntBase, "a b"), filepath.Join(gamedrive.MntBase, "x/y")} {
		if p, err := PlaceFor(disk, id); err == nil {
			t.Errorf("PlaceFor(%q) = %+v", disk, p)
		}
	}
	if _, err := PlaceFor("/var", "../x"); err == nil {
		t.Error("PlaceFor took a bad id")
	}
	a := &App{ID: id, Disk: "/nowhere"}
	if a.Root() != "" {
		t.Error("Root of a bad disk")
	}
}

func TestLocate(t *testing.T) {
	b := newFakeBox(t)
	sys := &App{ID: "aq3x7kd2mwp", Disk: "/var"}
	if _, err := Locate(b.ms, sys); gamedrive.CodeOf(err) != gamedrive.CodeFilesMissing {
		t.Errorf("missing system root: %v", err)
	}
	if err := os.MkdirAll(sys.Root(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Locate(b.ms, sys); err != nil {
		t.Errorf("system root: %v", err)
	}

	game := &App{ID: "az7tq2rkxva", Disk: filepath.Join(gamedrive.MntBase, "SATA1TB"), UUID: testUUID}
	if err := os.MkdirAll(game.Root(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Locate(b.ms, game); gamedrive.CodeOf(err) != gamedrive.CodeFilesMissing {
		t.Errorf("no marker: %v", err)
	}
	p, _ := game.Place()
	if err := gamedrive.WriteMarker(p, testUUID, -1, -1); err != nil {
		t.Fatal(err)
	}
	if _, err := Locate(b.ms, game); err != nil {
		t.Errorf("game root: %v", err)
	}
	if _, err := Locate(b.ms[:1], game); gamedrive.CodeOf(err) != gamedrive.CodeNotConnected {
		t.Errorf("unmounted: %v", err)
	}
}

func TestJudge(t *testing.T) {
	b := newFakeBox(t)
	cases := []struct {
		disk, uuid, reason string
	}{
		{"/var", "", ""},
		{filepath.Join(gamedrive.MntBase, "SATA1TB"), testUUID, ""},
		{filepath.Join(gamedrive.MntBase, "USB"), "", ReasonWrongFS},
		{filepath.Join(gamedrive.MntBase, "Gone"), "", ReasonNotConnected},
		{"/home", "", ReasonUnknownDrive},
	}
	for _, c := range cases {
		uuid, reason := Judge(b.ms, c.disk)
		if uuid != c.uuid || reason != c.reason {
			t.Errorf("Judge(%q) = %q, %q; want %q, %q", c.disk, uuid, reason, c.uuid, c.reason)
		}
	}
	// A drive whose device has no UUID link.
	ms := append(b.ms, gamedrive.Mount{Point: filepath.Join(gamedrive.MntBase, "New"), FSType: "xfs", Source: filepath.Join(b.root, "dev/sdd1")})
	if _, reason := Judge(ms, filepath.Join(gamedrive.MntBase, "New")); reason != ReasonNotConnected {
		t.Errorf("no uuid: %q", reason)
	}
	f, err := Folder("/var")
	if err != nil || f.Dir() != filepath.Join(config.GamerHome, ".local/share/vaporos/apps") {
		t.Errorf("Folder: %+v, %v", f, err)
	}
}

func TestTrashName(t *testing.T) {
	const id = "aq3x7kd2mwp"
	n := TrashName(id, time.Unix(1, 5))
	if n != ".trash-aq3x7kd2mwp-1000000005" {
		t.Errorf("TrashName = %q", n)
	}
	if got, ok := ParseTrashName(n); !ok || got != id {
		t.Errorf("ParseTrashName(%q) = %q, %v", n, got, ok)
	}
	for _, s := range []string{id, ".trash-" + id, ".trash-" + id + "-", ".trash-" + id + "-x", ".trash-bad-1", fmt.Sprintf(".trash-%s-1-2", id)} {
		if _, ok := ParseTrashName(s); ok {
			t.Errorf("ParseTrashName(%q) took it", s)
		}
	}
}
