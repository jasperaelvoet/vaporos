package gamedrive

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jasperaelvoet/vaporos/internal/config"
)

const (
	sysUUID   = "5f0c1e8a-3b2d-4c6e-9a71-0d2f4b6c8e10"
	gameUUID  = "a1b2c3d4-e5f6-4789-8abc-def012345678"
	otherUUID = "0f1e2d3c-4b5a-4697-8877-665544332211"
)

// app is an app's layout, as Apps lays out one root per id.
var app = Layout{Home: ".local/share/vaporos/apps/aabcdefghij", Drive: "VaporOS/apps/aabcdefghij"}

// box is a fake PC: the system drive mounted at root (vapor's home is on
// it) and a game drive at <root>/var/mnt/SATA1TB, with a mount table and
// /dev/disk/by-uuid.
type box struct {
	t       *testing.T
	root    string
	mnt     string
	mounted bool
}

func newBox(t *testing.T) *box {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	b := &box{t: t, root: root, mounted: true}
	mi, uuid, mnt, home := MountInfoPath, ByUUIDDir, MntBase, config.GamerHome
	t.Cleanup(func() { MountInfoPath, ByUUIDDir, MntBase, config.GamerHome = mi, uuid, mnt, home })
	MntBase = filepath.Join(root, "var/mnt")
	MountInfoPath = filepath.Join(root, "mountinfo")
	ByUUIDDir = filepath.Join(root, "dev/disk/by-uuid")
	config.GamerHome = filepath.Join(root, "var/home/vapor")
	b.mnt = filepath.Join(MntBase, "SATA1TB")
	for _, d := range []string{b.mnt, config.GamerHome, ByUUIDDir} {
		must(t, os.MkdirAll(d, 0o755))
	}
	writeFile(t, filepath.Join(root, "dev/nvme0n1p4"), "")
	writeFile(t, filepath.Join(root, "dev/sdb1"), "")
	must(t, os.Symlink("../../nvme0n1p4", filepath.Join(ByUUIDDir, sysUUID)))
	must(t, os.Symlink("../../sdb1", filepath.Join(ByUUIDDir, gameUUID)))
	b.writeMounts()
	return b
}

func (b *box) writeMounts() {
	lines := []string{
		"22 1 259:2 / / ro,relatime shared:1 - erofs /dev/nvme0n1p2 ro,user_xattr",
		fmt.Sprintf("23 22 259:4 /var %s rw,relatime shared:2 - ext4 %s/dev/nvme0n1p4 rw", b.root, b.root),
	}
	if b.mounted {
		lines = append(lines, fmt.Sprintf("40 23 8:17 / %s rw,noatime shared:20 - ext4 %s/dev/sdb1 rw", b.mnt, b.root))
	}
	writeFile(b.t, MountInfoPath, strings.Join(lines, "\n")+"\n")
}

func (b *box) mounts() []Mount {
	b.t.Helper()
	ms, err := ReadMounts()
	must(b.t, err)
	return ms
}

func TestParseMountInfo(t *testing.T) {
	ms := ParseMountInfo([]byte(`22 1 259:2 / / ro,relatime shared:1 - erofs /dev/nvme0n1p2 ro,user_xattr
25 22 259:4 /var /var rw,relatime shared:2 - ext4 /dev/nvme0n1p4 rw
41 25 0:44 / /var/mnt/Games\040Drive rw,noatime shared:20 master:3 - btrfs /dev/sdc1 rw,space_cache=v2,subvolid=5,subvol=/
not a mount line
42 25 8:17 / /var/mnt/SATA1TB rw shared:21 -
`))
	want := []Mount{
		{"/", "erofs", "/dev/nvme0n1p2"},
		{"/var", "ext4", "/dev/nvme0n1p4"},
		{"/var/mnt/Games Drive", "btrfs", "/dev/sdc1"},
	}
	if len(ms) != len(want) {
		t.Fatalf("got %+v", ms)
	}
	for i := range want {
		if ms[i] != want[i] {
			t.Errorf("line %d: %+v, want %+v", i, ms[i], want[i])
		}
	}
	if s := unescapeMount(`a\040b\134c\04`); s != `a b\c\04` {
		t.Errorf("unescape: %q", s)
	}
}

func TestMountOf(t *testing.T) {
	ms := []Mount{
		{"/", "erofs", "/dev/a"},
		{"/var", "ext4", "/dev/b"},
		{"/var/mnt/SATA1TB", "ext4", "/dev/old"},
		{"/var/mnt/SATA1TB", "xfs", "/dev/c"}, // mounted over the first
		{"/var/mnt/SATA", "ext4", "/dev/d"},
	}
	for p, want := range map[string]string{
		"/usr/bin":                              "/dev/a",
		"/var/home/vapor/x":                     "/dev/b",
		"/var/mnt/SATA1TB":                      "/dev/c",
		"/var/mnt/SATA1TB/VaporOS/star-citizen": "/dev/c",
		"/var/mnt/SATA1TBX/VaporOS":             "/dev/b",
		"/var/mnt/SATA/x":                       "/dev/d",
	} {
		if m, ok := MountOf(ms, p); !ok || m.Source != want {
			t.Errorf("%s: %+v, want %s", p, m, want)
		}
	}
	if m, ok := MountOf(nil, "/x"); ok {
		t.Errorf("no mounts: %+v", m)
	}
}

func TestLayoutFor(t *testing.T) {
	b := newBox(t)
	sys := filepath.Join(config.GamerHome, ".local/share/vaporos/apps/aabcdefghij")
	if app.SystemDir() != sys {
		t.Errorf("SystemDir %q", app.SystemDir())
	}
	for _, disk := range []string{"/var", "/state"} {
		p, err := app.For(disk)
		if err != nil || !p.System || p.Dir() != sys || p.Disk != SystemDisk || p.Name != "the system drive" || p.Base != config.GamerHome {
			t.Errorf("%q: %+v, %v", disk, p, err)
		}
	}
	if p, err := app.For(""); CodeOf(err) != CodeNoDrive {
		t.Errorf("no drive: %+v, %v", p, err)
	}
	p, err := app.For(b.mnt)
	if err != nil || p.System || p.Dir() != b.mnt+"/VaporOS/apps/aabcdefghij" || p.Base != b.mnt || p.Rel != app.Drive || p.Name != "SATA1TB" {
		t.Errorf("game drive: %+v, %v", p, err)
	}
	for _, disk := range []string{b.mnt + "/SteamLibrary", "/efi", MntBase, MntBase + "/..", MntBase + "/.", MntBase + "/Games Drive", "/var/lib/vos", "/var/", "/"} {
		if p, err := app.For(disk); CodeOf(err) != CodeUnknownDrive {
			t.Errorf("%q: %+v, %v", disk, p, err)
		}
	}
	if Normalize("/mnt/SATA1TB") != MntBase+"/SATA1TB" || Normalize("/state") != SystemDisk || Normalize("/var") != SystemDisk {
		t.Error("Normalize")
	}
	for _, l := range []Layout{{}, {Home: "x"}, {Home: "/abs", Drive: "d"}, {Home: "a/../b", Drive: "d"}, {Home: "h", Drive: "../d"}, {Home: ".", Drive: "d"}} {
		if p, err := l.For(SystemDisk); err == nil || CodeOf(err) != "" {
			t.Errorf("layout %+v: %+v, %v", l, p, err)
		}
		if _, ok := l.Of(sys); ok {
			t.Errorf("layout %+v knows %s", l, sys)
		}
	}
}

func TestLayoutOf(t *testing.T) {
	b := newBox(t)
	for dir, disk := range map[string]string{app.SystemDir(): SystemDisk, b.mnt + "/VaporOS/apps/aabcdefghij": b.mnt} {
		if p, ok := app.Of(dir); !ok || p.Disk != disk || p.Dir() != dir {
			t.Errorf("%s: %+v, %v", dir, p, ok)
		}
	}
	other := Layout{Home: ".local/share/vaporos/apps/abbbbbbbbbb", Drive: "VaporOS/apps/abbbbbbbbbb"}
	for _, d := range []string{
		b.mnt + "/VaporOS/apps",
		b.mnt + "/VaporOS/apps/aabcdefghij/pfx",
		b.mnt + "/VaporOS/apps/abbbbbbbbbb",
		other.SystemDir(),
		b.mnt + "/x/../VaporOS/apps/aabcdefghij",
		MntBase + "/a b/VaporOS/apps/aabcdefghij",
		MntBase + "/../VaporOS/apps/aabcdefghij",
		"/tmp/aabcdefghij",
		"",
	} {
		if p, ok := app.Of(d); ok {
			t.Errorf("%q is known: %+v", d, p)
		}
	}
}

func TestDriveMountAndOnDrive(t *testing.T) {
	b := newBox(t)
	game, _ := app.For(b.mnt)
	sys, _ := app.For(SystemDisk)
	ms := b.mounts()
	if m, err := DriveMount(ms, game); err != nil || m.Point != b.mnt || m.FSType != "ext4" {
		t.Errorf("game drive: %+v, %v", m, err)
	}
	if m, err := DriveMount(ms, sys); err != nil || m.Point != b.root {
		t.Errorf("system drive: %+v, %v", m, err)
	}
	if uuid, err := FSUUID(filepath.Join(b.root, "dev/sdb1")); err != nil || uuid != gameUUID {
		t.Errorf("game drive's UUID: %q, %v", uuid, err)
	}
	if _, err := FSUUID(filepath.Join(b.root, "dev/sdz9")); err == nil {
		t.Error("a device without a UUID has one")
	}
	if _, err := OnDrive(ms, game, strings.ToUpper(gameUUID)); err != nil {
		t.Errorf("its drive, in capitals: %v", err)
	}
	for _, uuid := range []string{sysUUID, otherUUID, ""} {
		if _, err := OnDrive(ms, game, uuid); CodeOf(err) != CodeNotConnected {
			t.Errorf("game drive, %q: %v", uuid, err)
		}
	}
	// The system drive: its own UUID, or none recorded (Apps).
	for _, uuid := range []string{sysUUID, ""} {
		if m, err := OnDrive(ms, sys, uuid); err != nil || m.Point != b.root {
			t.Errorf("system drive, %q: %+v, %v", uuid, m, err)
		}
	}
	if _, err := OnDrive(ms, sys, gameUUID); CodeOf(err) != CodeFilesMissing {
		t.Errorf("system drive, another filesystem: %v", err)
	}

	b.mounted = false
	b.writeMounts()
	ms = b.mounts()
	if _, err := DriveMount(ms, game); CodeOf(err) != CodeNotConnected {
		t.Errorf("unplugged: %v", err)
	}
	ms = append(ms, Mount{Point: b.mnt, FSType: "ext4", Source: b.root + "/dev/sdb1"}, Mount{Point: b.mnt + "/VaporOS", FSType: "tmpfs", Source: "tmpfs"})
	if _, err := DriveMount(ms, game); CodeOf(err) != CodeNotConnected {
		t.Errorf("a mount on its VaporOS folder: %v", err)
	}
	if _, err := DriveMount(nil, sys); CodeOf(err) != CodeFilesMissing {
		t.Errorf("no mount table, system drive: %v", err)
	}
}

func TestLocate(t *testing.T) {
	b := newBox(t)
	game, _ := app.For(b.mnt)
	sys, _ := app.For(SystemDisk)
	ms := b.mounts()
	check := func(name string, p Place, uuid, want string) {
		t.Helper()
		if _, err := Locate(ms, p, uuid); CodeOf(err) != want || (want == "") != (err == nil) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	check("a missing root", game, gameUUID, CodeFilesMissing)
	must(t, os.MkdirAll(game.Dir(), 0o755))
	check("a root without a marker", game, gameUUID, CodeFilesMissing)
	must(t, WriteMarker(game, gameUUID, -1, -1))
	if got := readFile(t, filepath.Join(game.Dir(), Marker)); got != gameUUID+"\n" {
		t.Errorf("marker %q", got)
	}
	check("the root as made", game, gameUUID, "")
	check("no filesystem recorded", game, "", CodeNotConnected)
	check("another filesystem recorded", game, otherUUID, CodeNotConnected)
	must(t, WriteMarker(game, sysUUID, -1, -1))
	check("a root copied from another drive", game, gameUUID, CodeFilesMissing)
	must(t, WriteMarker(game, gameUUID, -1, -1))

	b.mounted = false
	b.writeMounts()
	ms = b.mounts()
	check("unplugged, the folder on the system drive", game, gameUUID, CodeNotConnected)
	b.mounted = true
	b.writeMounts()
	ms = b.mounts()

	must(t, os.Rename(b.mnt+"/VaporOS", b.mnt+"/Elsewhere"))
	must(t, os.Symlink("Elsewhere", b.mnt+"/VaporOS"))
	check("a symlink above the root", game, gameUUID, CodeFilesMissing)

	// On the system drive without a recorded filesystem, there is no
	// marker: the root must be there, reached without a symlink.
	check("system drive, no root", sys, "", CodeFilesMissing)
	elsewhere := filepath.Join(b.root, "elsewhere")
	must(t, os.MkdirAll(elsewhere, 0o755))
	must(t, os.MkdirAll(filepath.Dir(sys.Dir()), 0o755))
	must(t, os.Symlink(elsewhere, sys.Dir()))
	check("system drive, a symlinked root", sys, "", CodeFilesMissing)
	must(t, os.Remove(sys.Dir()))
	writeFile(t, sys.Dir(), "")
	check("system drive, a file for a root", sys, "", CodeFilesMissing)
	must(t, os.Remove(sys.Dir()))
	must(t, os.Mkdir(sys.Dir(), 0o700))
	check("system drive", sys, "", "")
	// With a recorded filesystem, as Star Citizen's, the marker counts.
	check("system drive, recorded, no marker", sys, sysUUID, CodeFilesMissing)
	must(t, WriteMarker(sys, sysUUID, -1, -1))
	check("system drive, recorded", sys, sysUUID, "")
	check("system drive, another filesystem recorded", sys, gameUUID, CodeFilesMissing)
}

func TestHelpers(t *testing.T) {
	if !ValidUUID(gameUUID) || !ValidUUID("E0A133F2B4C5D6E7") || ValidUUID("") || ValidUUID("../x") {
		t.Error("ValidUUID")
	}
	if !SafePath("/var/mnt/SATA1TB/VaporOS/apps/aabcdefghij") || SafePath("/var/mnt/Games Drive") || SafePath("relative") || SafePath("/a,b") {
		t.Error("SafePath")
	}
	fs := Filesystems()
	fs[0] = "vfat"
	if Filesystems()[0] != "ext4" {
		t.Error("Filesystems is shared")
	}
	if n, err := Free(t.TempDir()); err != nil || n == 0 {
		t.Errorf("Free: %d, %v", n, err)
	}
	err := NotThere(Place{Name: "x"}, "gone %d", 1)
	if CodeOf(err) != CodeNotConnected || err.Error() != "drive-not-connected: gone 1" {
		t.Errorf("NotThere: %v", err)
	}
	if CodeOf(fmt.Errorf("wrapped: %w", err)) != CodeNotConnected || CodeOf(os.ErrNotExist) != "" {
		t.Error("CodeOf")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte(s), 0o644))
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	must(t, err)
	return string(b)
}
