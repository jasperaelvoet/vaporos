package userapps

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// trashPlace is the apps/ folder that holds the trash folder dir, and
// dir's name, when dir is one: .trash-<id>-<n> right in the system
// drive's apps/ folder or in a game drive's.
func trashPlace(dir string) (gamedrive.Place, string, bool) {
	name, parent := filepath.Base(dir), filepath.Dir(dir)
	if _, ok := ParseTrashName(name); !ok {
		return gamedrive.Place{}, "", false
	}
	disk := gamedrive.SystemDisk
	if rest, ok := strings.CutPrefix(parent, gamedrive.MntBase+"/"); ok {
		drive, sub, _ := strings.Cut(rest, "/")
		if sub != config.AppsDriveSubdir {
			return gamedrive.Place{}, "", false
		}
		disk = filepath.Join(gamedrive.MntBase, drive)
	}
	p, err := Folder(disk)
	if err != nil || p.Dir() != parent {
		return gamedrive.Place{}, "", false
	}
	return p, name, true
}

// purge deletes the trash folder name in the apps/ folder p, never
// leaving p's filesystem, once p's drive is mounted where it belongs.
func purge(ctx context.Context, p gamedrive.Place, name string) error {
	ms, err := cliMounts()
	if err != nil {
		return err
	}
	if _, err := gamedrive.DriveMount(ms, p); err != nil {
		return err
	}
	fd, err := openPlaceDir(p)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return jobFail(CodePurgeFailed, "%v", err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return jobFail(CodePurgeFailed, "%v", err)
	}
	if err := removeTreeAt(ctx, fd, name, uint64(st.Dev)); err != nil {
		return jobFail(CodePurgeFailed, "%s: %v", filepath.Join(p.Dir(), name), err)
	}
	return nil
}
