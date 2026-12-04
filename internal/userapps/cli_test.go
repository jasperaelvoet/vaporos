package userapps

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// cliBox is a fakeBox with apps.json, vapor running the commands and
// the mount table they read.
type cliBox struct {
	*fakeBox
	t   *testing.T
	rec *Record
}

func newCLIBox(t *testing.T) *cliBox {
	t.Helper()
	fb := newFakeBox(t)
	state, euid, mounts := config.StateDir, cliGeteuid, cliMounts
	t.Cleanup(func() { config.StateDir, cliGeteuid, cliMounts = state, euid, mounts })
	config.StateDir = filepath.Join(fb.root, "var/lib/vos")
	cliMust(t, os.MkdirAll(config.StateDir, 0o755))
	cliGeteuid = func() int { return 1000 }
	b := &cliBox{fakeBox: fb, t: t, rec: &Record{Schema: Schema}}
	cliMounts = func() ([]gamedrive.Mount, error) { return b.ms, nil }
	return b
}

// add records a and makes its root as vosd does; it answers the root.
func (b *cliBox) add(a *App) string {
	b.t.Helper()
	b.rec.Apps = append(b.rec.Apps, a)
	cliMust(b.t, Save(config.AppsFile(), b.rec))
	root := a.Root()
	cliMust(b.t, os.MkdirAll(filepath.Join(root, "files"), 0o755))
	cliMust(b.t, os.Chmod(root, 0o700))
	if p, _ := a.Place(); !p.System {
		cliMust(b.t, gamedrive.WriteMarker(p, a.UUID, -1, -1))
	}
	return root
}

func (b *cliBox) run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runCLI(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func cliMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func cliWrite(t *testing.T, p string, b []byte) {
	t.Helper()
	cliMust(t, os.MkdirAll(filepath.Dir(p), 0o755))
	cliMust(t, os.WriteFile(p, b, 0o644))
}

func TestCLIUsage(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(portable())
	for _, args := range [][]string{
		nil,
		{"frobnicate"},
		{"scan"},
		{"scan", "--root", "relative/path"},
		{"scan", "--root", root + "/"},
		{"scan", "--root", root, "extra"},
		{"scan", "--root", filepath.Join(filepath.Dir(root), "ab2cd3ef4gh")},
		{"unpack", "--files-root", root, "--archive=other.zip"},
		{"unpack", "--files-root", root, "--archive", "game.zip"},
		{"unpack", "--files-root", root},
		{"unpack", "--root", root, "--archive=game.zip"},
		{"installers", "--files-root", root},
		{"verify", "--files-root", root}, // a portable app
		{"verify", "--root", root},
		{"cls-fix", "--root", root, "--watch", "1234"}, // a portable app
		{"cls-fix", "--files-root", root, "--watch", "1234"},
		{"bsdtar", "x"},
		{"purge", "--dir", root},
		{"purge", "--dir", "/tmp/.trash-az7tq2rkxva-1"},
	} {
		if code, out, _ := b.run(args...); code != 2 || out != "" {
			t.Errorf("%q: exit %d, %q; want 2 and nothing on stdout", args, code, out)
		}
	}
	cliGeteuid = func() int { return 0 }
	if code, _, errs := b.run("scan", "--root", root); code != 2 || !strings.Contains(errs, "not as root") {
		t.Errorf("as root: exit %d, %q", code, errs)
	}
}

func TestCLIDriveJudged(t *testing.T) {
	b := newCLIBox(t)
	a := &App{ID: "ae2cd3ef4gh", Key: "ae2cd3ef4gh", Name: "On SATA", Kind: KindWindows, Source: SourceExe,
		Disk: filepath.Join(gamedrive.MntBase, "SATA1TB"), UUID: testUUID,
		FilesDisk: filepath.Join(gamedrive.MntBase, "SATA1TB"), FilesUUID: testUUID, Files: []File{{"game.exe", 2}},
		State: StateReady, Phase: PhasePlay, Created: "2026-12-03T11:00:00Z"}
	root := b.add(a)
	if code, out, _ := b.run("scan", "--root", root); code != 0 || !strings.HasPrefix(out, `{"candidates":`) {
		t.Fatalf("connected: exit %d, %q", code, out)
	}
	all := b.ms
	b.ms = all[:1]
	if code, out, _ := b.run("scan", "--root", root); code != 1 || out != `{"refused":"drive-not-connected"}`+"\n" {
		t.Errorf("unplugged: exit %d, %q", code, out)
	}
	b.ms = all
	cliMust(t, os.Remove(filepath.Join(root, gamedrive.Marker)))
	if code, out, _ := b.run("scan", "--root", root); code != 1 || out != `{"refused":"files-missing"}`+"\n" {
		t.Errorf("no marker: exit %d, %q", code, out)
	}
}

// A drive that goes during the unpack is the drive's refusal, whatever
// the unpack's own: the app waits for it instead of failing.
func TestCLIDriveGoneDuringUnpack(t *testing.T) {
	b := newCLIBox(t)
	disk := filepath.Join(gamedrive.MntBase, "SATA1TB")
	a := &App{ID: "ae2cd3ef4gh", Key: "ae2cd3ef4gh", Name: "On SATA", Kind: KindWindows, Source: SourceArchive,
		Disk: disk, UUID: testUUID, FilesDisk: disk, FilesUUID: testUUID, Files: []File{{"game.zip", 4}},
		State: StateUnpacking, Phase: PhasePlay, Created: "2026-12-03T11:00:00Z"}
	root := b.add(a)
	cliWrite(t, filepath.Join(root, "files", "game.zip"), []byte("junk"))
	if code, out, _ := b.run("unpack", "--files-root", root, "--archive=game.zip"); code != 1 || out != `{"refused":"bad-archive"}`+"\n" {
		t.Fatalf("connected: exit %d, %q", code, out)
	}
	all, calls := b.ms, 0
	cliMounts = func() ([]gamedrive.Mount, error) {
		if calls++; calls > 1 {
			return all[:1], nil
		}
		return all, nil
	}
	if code, out, _ := b.run("unpack", "--files-root", root, "--archive=game.zip"); code != 1 || out != `{"refused":"drive-not-connected"}`+"\n" {
		t.Errorf("unplugged during it: exit %d, %q", code, out)
	}
}

func TestCLIVerifyAndClsFix(t *testing.T) {
	b := newCLIBox(t)
	idle := cliIdle
	t.Cleanup(func() { cliIdle = idle })
	cliIdle = func() {} // not the test's own threads
	a := installerApp()
	a.Files = []File{{"setup.exe", 2}, {"MD5/list.md5", 2}}
	root := b.add(a)
	cliWrite(t, filepath.Join(root, "files/setup.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "files/MD5/list.md5"), []byte(md5hex("MZ")+" *..\\setup.exe\r\n"))
	code, out, errs := b.run("verify", "--files-root", root)
	if code != 0 || out != `{"checked":"ok","damaged":[],"files":1,"bytes":2}`+"\n" || !strings.Contains(errs, `{"bytes":2,"total":2}`) {
		t.Fatalf("verify: exit %d, %q, %q", code, out, errs)
	}
	for _, args := range [][]string{
		{"cls-fix", "--root", root},
		{"cls-fix", "--root", root, "--watch", "1"},
		{"cls-fix", "--root", root, "--watch", "x"},
	} {
		if code, out, _ := b.run(args...); code != 2 || out != "" {
			t.Errorf("%q: exit %d, %q", args, code, out)
		}
	}
	old := procDir
	t.Cleanup(func() { procDir = old })
	procDir = t.TempDir() // no such pid: it ends at once
	if code, out, errs := b.run("cls-fix", "--root", root, "--watch", "4242"); code != 0 || out != "" || errs != "" {
		t.Fatalf("cls-fix: exit %d, %q, %q", code, out, errs)
	}
}

// A file the check cannot read is damaged while its drive holds, and the
// drive's refusal once the drive went during the check (judged at once,
// or a moment later), so the check runs again.
func TestCLIVerifyDriveGone(t *testing.T) {
	b := newCLIBox(t)
	idle, again := cliIdle, verifyAgain
	t.Cleanup(func() { cliIdle, verifyAgain = idle, again })
	cliIdle, verifyAgain = func() {}, 0
	disk := filepath.Join(gamedrive.MntBase, "SATA1TB")
	a := installerApp()
	a.Disk, a.UUID, a.FilesDisk, a.FilesUUID = disk, testUUID, disk, testUUID
	a.Files = []File{{"setup.exe", 2}, {"fg-01.bin", 4}, {"MD5/list.md5", 2}}
	root := b.add(a)
	cliWrite(t, filepath.Join(root, "files/setup.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "files/fg-01.bin"), []byte("part"))
	cliWrite(t, filepath.Join(root, "files/MD5/list.md5"), []byte(md5hex("MZ")+" *..\\setup.exe\r\n"+md5hex("part")+" *..\\fg-01.bin\r\n"))
	cliMust(t, os.Chmod(filepath.Join(root, "files/fg-01.bin"), 0))
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "files/fg-01.bin"), 0o644) })
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	code, out, _ := b.run("verify", "--files-root", root)
	if code != 0 || out != `{"checked":"damaged","damaged":["fg-01.bin"],"files":2,"bytes":2}`+"\n" {
		t.Fatalf("connected: exit %d, %q", code, out)
	}
	all := b.ms
	for _, after := range []int{1, 2} { // gone at the first judgement after, or at the second
		calls := 0
		cliMounts = func() ([]gamedrive.Mount, error) {
			if calls++; calls > after {
				return all[:1], nil
			}
			return all, nil
		}
		if code, out, _ := b.run("verify", "--files-root", root); code != 1 || out != `{"refused":"drive-not-connected"}`+"\n" {
			t.Errorf("gone after %d judgements: exit %d, %q", after, code, out)
		}
	}
	// Every file read: the place is not judged again.
	cliMust(t, os.Chmod(filepath.Join(root, "files/fg-01.bin"), 0o644))
	calls := 0
	cliMounts = func() ([]gamedrive.Mount, error) {
		if calls++; calls > 1 {
			return all[:1], nil
		}
		return all, nil
	}
	if code, out, _ := b.run("verify", "--files-root", root); code != 0 || out != `{"checked":"ok","damaged":[],"files":2,"bytes":6}`+"\n" {
		t.Errorf("all read: exit %d, %q", code, out)
	}
}
