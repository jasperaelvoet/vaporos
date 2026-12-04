package userapps

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// The reasons a place cannot take an app (GET /apps, places).
const (
	ReasonNotConnected = gamedrive.CodeNotConnected
	ReasonWrongFS      = "wrong-filesystem"
	ReasonUnknownDrive = gamedrive.CodeUnknownDrive
)

// Layout is where the app id's root goes on each drive.
func Layout(id string) gamedrive.Layout {
	return gamedrive.Layout{Home: path.Join(config.AppsGamerSubdir, id), Drive: path.Join(config.AppsDriveSubdir, id)}
}

// folders is the layout of the apps/ folders that hold the roots and the
// trash.
func folders() gamedrive.Layout {
	return gamedrive.Layout{Home: config.AppsGamerSubdir, Drive: config.AppsDriveSubdir}
}

// PlaceFor is where the app id's root goes on disk: "/var" or
// "/var/mnt/<name>". Its root must be a path cmd and pressure-vessel take
// unquoted.
func PlaceFor(disk, id string) (gamedrive.Place, error) {
	if !ValidID(id) {
		return gamedrive.Place{}, fmt.Errorf("bad app id %q", id)
	}
	p, err := Layout(id).For(disk)
	if err != nil {
		return gamedrive.Place{}, err
	}
	if !gamedrive.SafePath(p.Dir()) {
		return gamedrive.Place{}, &gamedrive.Refusal{Code: gamedrive.CodeUnknownDrive,
			Err: fmt.Errorf("the root %q holds characters cmd would misread", p.Dir())}
	}
	return p, nil
}

// Place is where a's root is.
func (a *App) Place() (gamedrive.Place, error) { return PlaceFor(a.Disk, a.ID) }

// Root is a's root, "" when its disk names no place.
func (a *App) Root() string {
	p, err := a.Place()
	if err != nil {
		return ""
	}
	return p.Dir()
}

// FilesPlace is where a's files root is: its root's place unless a
// setup's files are on another drive.
func (a *App) FilesPlace() (gamedrive.Place, error) { return PlaceFor(a.FilesDisk, a.ID) }

// FilesRoot is the folder that holds a's files/, "" when its files_disk
// names no place.
func (a *App) FilesRoot() string {
	p, err := a.FilesPlace()
	if err != nil {
		return ""
	}
	return p.Dir()
}

// Locate is the one judgement of whether a's root can be used: the
// mount of its drive, or a refusal whose gamedrive.CodeOf is
// drive-not-connected or files-missing.
func Locate(ms []gamedrive.Mount, a *App) (gamedrive.Mount, error) {
	p, err := a.Place()
	if err != nil {
		return gamedrive.Mount{}, err
	}
	return gamedrive.Locate(ms, p, a.UUID)
}

// LocateFiles is Locate for a's files root (the same as Locate unless
// the app is split).
func LocateFiles(ms []gamedrive.Mount, a *App) (gamedrive.Mount, error) {
	p, err := a.FilesPlace()
	if err != nil {
		return gamedrive.Mount{}, err
	}
	return gamedrive.Locate(ms, p, a.FilesUUID)
}

// Folder is disk's apps/ folder, where its roots and its trash are.
func Folder(disk string) (gamedrive.Place, error) {
	p, err := folders().For(disk)
	if err != nil {
		return gamedrive.Place{}, err
	}
	if !gamedrive.SafePath(p.Dir()) {
		return gamedrive.Place{}, &gamedrive.Refusal{Code: gamedrive.CodeUnknownDrive,
			Err: fmt.Errorf("the folder %q holds characters cmd would misread", p.Dir())}
	}
	return p, nil
}

// Judge says whether a new app may go on disk: the uuid to record ("" on
// the system drive), or the reason it may not. ms is the mount table.
func Judge(ms []gamedrive.Mount, disk string) (uuid, reason string) {
	p, err := Folder(disk)
	if err != nil {
		return "", ReasonUnknownDrive
	}
	m, err := gamedrive.DriveMount(ms, p)
	if err != nil {
		return "", ReasonNotConnected
	}
	if p.System {
		return "", ""
	}
	if !slices.Contains(gamedrive.Filesystems(), m.FSType) {
		return "", ReasonWrongFS
	}
	id, err := gamedrive.FSUUID(m.Source)
	if err != nil || !gamedrive.ValidUUID(id) {
		return "", ReasonNotConnected
	}
	return id, ""
}

// TrashName is the name a removed root gets beside the others.
func TrashName(id string, t time.Time) string {
	return ".trash-" + id + "-" + strconv.FormatInt(t.UnixNano(), 10)
}

// ParseTrashName is the app id of a trash folder's name.
func ParseTrashName(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, ".trash-")
	if !ok {
		return "", false
	}
	id, n, ok := strings.Cut(rest, "-")
	if !ok || !ValidID(id) || n == "" {
		return "", false
	}
	if _, err := strconv.ParseUint(n, 10, 63); err != nil {
		return "", false
	}
	return id, true
}
