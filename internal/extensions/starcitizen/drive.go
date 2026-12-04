package starcitizen

import (
	"errors"
	"path"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// place is where Star Citizen's prefix goes on one drive; mount is one
// line of the mount table.
type (
	place = gamedrive.Place
	mount = gamedrive.Mount
)

const systemDisk = gamedrive.SystemDisk

// layout is where Star Citizen's one prefix goes on either drive.
func layout() gamedrive.Layout {
	return gamedrive.Layout{Home: path.Join(config.ExtGamerDataSubdir, ID), Drive: "VaporOS/" + ID}
}

// systemPrefix is the prefix on the system drive: the home data area.
func systemPrefix() string { return layout().SystemDir() }

func normalizeDisk(disk string) string { return gamedrive.Normalize(disk) }

// placeFor reads the disk setting: "" is no drive picked yet, /var the
// system drive, /var/mnt/<name> a game drive VaporOS mounts.
func placeFor(disk string) (place, error) {
	p, err := layout().For(disk)
	return p, fromDrive(err)
}

// placeOf is the place whose prefix is prefix, false for any other
// directory: the hook and the vapor-side command work in no other.
func placeOf(prefix string) (place, bool) { return layout().Of(prefix) }

func readMounts() ([]mount, error) { return gamedrive.ReadMounts() }

// locate is the one judgement of whether Star Citizen's files at p can
// be used, for the card's status, fetch-installer and the launch hook
// alike (gamedrive.Locate). uuid is the filesystem Install recorded
// (state.json). Install, which writes the marker, asks only for the drive
// (onDrive, or driveMount for a prefix it has not recorded).
func locate(ms []mount, p place, uuid string) (mount, error) {
	m, err := gamedrive.Locate(ms, p, uuid)
	return m, fromDrive(err)
}

func driveMount(ms []mount, p place) (mount, error) {
	m, err := gamedrive.DriveMount(ms, p)
	return m, fromDrive(err)
}

func onDrive(ms []mount, p place, uuid string) (mount, error) {
	m, err := gamedrive.OnDrive(ms, p, uuid)
	return m, fromDrive(err)
}

func notThere(p place, format string, args ...any) error {
	return fromDrive(gamedrive.NotThere(p, format, args...))
}

func fsUUID(source string) (string, error) { return gamedrive.FSUUID(source) }

// fromDrive is gamedrive's refusal as the helper's, which the person
// reads as its code's sentence.
func fromDrive(err error) error {
	var r *gamedrive.Refusal
	if errors.As(err, &r) {
		return extensions.Refuse(r.Code, r.Err)
	}
	return err
}
