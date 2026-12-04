package userapps

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

func TestTrashPlace(t *testing.T) {
	newCLIBox(t)
	sys := filepath.Join(config.GamerHome, config.AppsGamerSubdir)
	game := filepath.Join(gamedrive.MntBase, "SATA1TB", config.AppsDriveSubdir)
	for dir, want := range map[string]string{
		filepath.Join(sys, ".trash-aq3x7kd2mwp-17"):                                  gamedrive.SystemDisk,
		filepath.Join(game, ".trash-aq3x7kd2mwp-17"):                                 filepath.Join(gamedrive.MntBase, "SATA1TB"),
		filepath.Join(sys, "aq3x7kd2mwp"):                                            "",
		filepath.Join(sys, ".trash-aq3x7kd2mwp-x"):                                   "",
		filepath.Join(sys, "sub", ".trash-aq3x7kd2mwp-1"):                            "",
		filepath.Join(gamedrive.MntBase, "SATA1TB", "Other", ".trash-aq3x7kd2mwp-1"): "",
		filepath.Join(gamedrive.MntBase, "SATA1TB", ".trash-aq3x7kd2mwp-1"):          "",
		"/tmp/.trash-aq3x7kd2mwp-1":                                                  "",
	} {
		p, name, ok := trashPlace(dir)
		if got := p.Disk; ok != (want != "") || (ok && (got != want || filepath.Join(p.Dir(), name) != dir)) {
			t.Errorf("trashPlace(%s) = %q %q %v, want %q", dir, got, name, ok, want)
		}
	}
}

func TestPurge(t *testing.T) {
	b := newCLIBox(t)
	folder := filepath.Join(config.GamerHome, config.AppsGamerSubdir)
	trash := filepath.Join(folder, ".trash-aq3x7kd2mwp-17")
	cliWrite(t, filepath.Join(trash, "pfx/drive_c/users/steamuser/save.dat"), []byte("save"))
	cliWrite(t, filepath.Join(trash, "files/game.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(trash, "ro/file.txt"), []byte("x"))
	cliMust(t, os.Chmod(filepath.Join(trash, "ro"), 0o555))
	outside := filepath.Join(b.root, "keep.txt")
	cliWrite(t, outside, []byte("keep"))
	cliMust(t, os.Symlink(outside, filepath.Join(trash, "link")))
	cliMust(t, os.Symlink(b.root, filepath.Join(trash, "files/dirlink")))
	other := filepath.Join(folder, "aq3x7kd2mwq")
	cliMust(t, os.MkdirAll(other, 0o700))

	if code, out, errs := b.run("purge", "--dir", trash); code != 0 || out != "{}\n" {
		t.Fatalf("exit %d, %q, %q", code, out, errs)
	}
	if _, err := os.Lstat(trash); !os.IsNotExist(err) {
		t.Errorf("the trash is still there: %v", err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "keep" {
		t.Errorf("a link was followed: %q, %v", got, err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another root went: %v", err)
	}
	// Gone already: nothing to do.
	if code, out, _ := b.run("purge", "--dir", trash); code != 0 || out != "{}\n" {
		t.Errorf("again: exit %d, %q", code, out)
	}
}

func TestPurgeDriveNotConnected(t *testing.T) {
	b := newCLIBox(t)
	trash := filepath.Join(gamedrive.MntBase, "SATA1TB", config.AppsDriveSubdir, ".trash-aq3x7kd2mwp-1")
	cliWrite(t, filepath.Join(trash, "x"), []byte("x"))
	b.ms = b.ms[:1]
	if code, out, _ := b.run("purge", "--dir", trash); code != 1 || out != `{"refused":"drive-not-connected"}`+"\n" {
		t.Errorf("exit %d, %q", code, out)
	}
	if _, err := os.Stat(trash); err != nil {
		t.Errorf("the trash went from a drive that isn't there: %v", err)
	}
}
