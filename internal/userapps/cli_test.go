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
		{"unpack", "--root", root, "--zip", "other.zip"},
		{"unpack", "--root", root},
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
		Disk: filepath.Join(gamedrive.MntBase, "SATA1TB"), UUID: testUUID, Files: []File{{"game.exe", 2}},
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
