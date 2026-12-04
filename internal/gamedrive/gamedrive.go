// Package gamedrive is where a Proton prefix lives on a drive, for Star
// Citizen and Apps alike: the system drive's place in vapor's home, or a
// game drive's /var/mnt/<name>/<rel>, and the one judgement of whether its
// files can be used (docs/CONTRACTS.md "Extensions", Star Citizen, Out of
// reach; "Apps", Places).
package gamedrive

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
)

// Where the system finds drives; variables for tests.
var (
	MountInfoPath = "/proc/self/mountinfo"
	ByUUIDDir     = "/dev/disk/by-uuid"
	MntBase       = "/var/mnt" // adopted game drives, /var/mnt/<name>
)

const (
	// SystemDisk is the disk setting's value for the system drive.
	SystemDisk = "/var"
	// Marker is the file in a prefix on a drive that holds the UUID of
	// the filesystem it was made on, one line.
	Marker = ".vaporos-drive"

	maxMountInfo = 4 << 20
	maxMarker    = 256
)

// The codes of the refusals: the same words for Star Citizen and Apps.
const (
	CodeNotConnected = "drive-not-connected" // a game drive not mounted at its folder, or holding another filesystem
	CodeFilesMissing = "files-missing"       // the drive is there and the files aren't
	CodeNoDrive      = "no-drive"
	CodeUnknownDrive = "unknown-drive"
)

var (
	nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	uuidRe = regexp.MustCompile(`^[0-9A-Fa-f][0-9A-Fa-f-]{3,63}$`)
	safeRe = regexp.MustCompile(`^/[A-Za-z0-9/._-]+$`)
)

// Filesystems are the ones a Proton prefix may be on: POSIX names and
// permissions.
func Filesystems() []string { return []string{"ext4", "btrfs", "xfs", "f2fs"} }

// ValidUUID reports whether s looks like a filesystem UUID.
func ValidUUID(s string) bool { return uuidRe.MatchString(s) }

// SafePath reports whether p is absolute and has only [A-Za-z0-9/._-]:
// what may go unquoted onto cmd's command line and into pressure-vessel's
// paths.
func SafePath(p string) bool { return safeRe.MatchString(p) }

// Refusal is an error whose Code the caller words.
type Refusal struct {
	Code string
	Err  error
}

func (r *Refusal) Error() string {
	if r.Err == nil {
		return r.Code
	}
	return r.Code + ": " + r.Err.Error()
}

func (r *Refusal) Unwrap() error { return r.Err }

func refuse(code, format string, args ...any) error {
	return &Refusal{Code: code, Err: fmt.Errorf(format, args...)}
}

// CodeOf is err's refusal code, "" for any other error.
func CodeOf(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

// Layout is where one prefix goes: Home beneath vapor's home on the system
// drive, Drive beneath a game drive's mount point. Both are clean relative
// paths.
type Layout struct {
	Home  string
	Drive string
}

func (l Layout) valid() bool {
	ok := func(rel string) bool {
		return rel != "" && rel != "." && !path.IsAbs(rel) && path.Clean(rel) == rel && !strings.HasPrefix(rel, "../") && rel != ".."
	}
	return ok(l.Home) && ok(l.Drive)
}

// Place is where a prefix goes on one drive: Rel beneath Base, a
// directory root may write through gamerfs (a game drive's mount point,
// or vapor's home on the system drive).
type Place struct {
	Disk   string // the disk setting it came from, normalized
	Base   string
	Rel    string
	Name   string // the drive in the person's words
	System bool
}

// Dir is the prefix's directory.
func (p Place) Dir() string { return filepath.Join(p.Base, p.Rel) }

// SystemDir is the prefix's directory on the system drive.
func (l Layout) SystemDir() string { return filepath.Join(config.GamerHome, l.Home) }

// Normalize maps the other spellings of a drive to one: /state (the
// system drive's folder, as earlier control centers offered it) to /var,
// /mnt/<name> to /var/mnt/<name>.
func Normalize(disk string) string {
	switch {
	case disk == "/state":
		return SystemDisk
	case strings.HasPrefix(disk, "/mnt/"):
		return MntBase + strings.TrimPrefix(disk, "/mnt")
	}
	return disk
}

// For reads a disk setting: "" is no drive picked yet, /var the system
// drive, /var/mnt/<name> a game drive VaporOS mounts.
func (l Layout) For(disk string) (Place, error) {
	if !l.valid() {
		return Place{}, fmt.Errorf("gamedrive: bad layout %+v", l)
	}
	switch disk = Normalize(disk); disk {
	case "":
		return Place{}, refuse(CodeNoDrive, "no drive picked")
	case SystemDisk:
		return Place{Disk: SystemDisk, Base: config.GamerHome, Rel: l.Home, Name: "the system drive", System: true}, nil
	}
	name, ok := strings.CutPrefix(disk, MntBase+"/")
	if !ok || !nameRe.MatchString(name) || name == "." || name == ".." {
		return Place{}, refuse(CodeUnknownDrive, "the disk setting %q names no drive", disk)
	}
	return Place{Disk: disk, Base: disk, Rel: l.Drive, Name: name}, nil
}

// Of is the place whose directory is dir, false for any other directory.
func (l Layout) Of(dir string) (Place, bool) {
	if !safeRe.MatchString(dir) || !l.valid() {
		return Place{}, false
	}
	if dir == l.SystemDir() {
		p, err := l.For(SystemDisk)
		return p, err == nil
	}
	rest, ok := strings.CutPrefix(dir, MntBase+"/")
	if !ok {
		return Place{}, false
	}
	name, tail, _ := strings.Cut(rest, "/")
	if tail != l.Drive {
		return Place{}, false
	}
	p, err := l.For(MntBase + "/" + name)
	return p, err == nil && p.Dir() == dir
}

// Mount is one line of the mount table.
type Mount struct {
	Point  string
	FSType string
	Source string
}

// ReadMounts reads the mount table.
func ReadMounts() ([]Mount, error) {
	f, err := os.Open(MountInfoPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxMountInfo))
	if err != nil {
		return nil, err
	}
	return ParseMountInfo(b), nil
}

// ParseMountInfo reads /proc/self/mountinfo:
//
//	36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
//
// Lines it cannot read are skipped.
func ParseMountInfo(b []byte) []Mount {
	var out []Mount
	for line := range bytes.Lines(b) {
		f := strings.Fields(string(line))
		sep := -1
		for i := 6; i < len(f); i++ {
			if f[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+2 >= len(f) {
			continue
		}
		out = append(out, Mount{Point: unescapeMount(f[4]), FSType: f[sep+1], Source: unescapeMount(f[sep+2])})
	}
	return out
}

// unescapeMount undoes the kernel's octal escapes (\040 for a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// MountOf returns the mount that holds p: the longest mount point above
// it, the last one mounted there.
func MountOf(ms []Mount, p string) (Mount, bool) {
	var best Mount
	found := false
	for _, m := range ms {
		if !within(p, m.Point) {
			continue
		}
		if !found || len(m.Point) >= len(best.Point) {
			best, found = m, true
		}
	}
	return best, found
}

func within(p, dir string) bool {
	return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/")
}

// Locate is the one judgement of whether the files at p can be used: the
// mount of p's drive, or a refusal with CodeNotConnected or
// CodeFilesMissing. uuid is the filesystem the caller recorded: the drive
// must be mounted at its folder and hold that filesystem (OnDrive) before
// its marker, read through gamerfs, is looked at, so another drive with
// the same name is one that isn't connected, never one whose files are
// gone. On the system drive an empty uuid is a place without a marker
// (Apps'): its directory must be there, reached without a symlink.
func Locate(ms []Mount, p Place, uuid string) (Mount, error) {
	m, err := OnDrive(ms, p, uuid)
	if err != nil {
		return Mount{}, err
	}
	if p.System && uuid == "" {
		if err := gamerfs.StatDir(p.Base, p.Rel); err != nil {
			return Mount{}, &Refusal{Code: CodeFilesMissing, Err: err}
		}
		return m, nil
	}
	b, err := gamerfs.ReadFile(p.Base, path.Join(p.Rel, Marker), maxMarker)
	if err != nil {
		return Mount{}, &Refusal{Code: CodeFilesMissing, Err: err}
	}
	if got := strings.TrimSpace(string(b)); !strings.EqualFold(got, uuid) {
		return Mount{}, refuse(CodeFilesMissing, "the marker in %s holds %q, not %s", p.Dir(), got, uuid)
	}
	return m, nil
}

// DriveMount is the mount p's directory is on. A game drive must be
// mounted exactly at its folder, with nothing mounted between it and the
// directory: an empty mount point holds the system drive, where 100 GB
// must never land by accident.
func DriveMount(ms []Mount, p Place) (Mount, error) {
	m, ok := MountOf(ms, p.Dir())
	switch {
	case !ok:
		return Mount{}, NotThere(p, "nothing is mounted above %s", p.Dir())
	case !p.System && m.Point != p.Base:
		return Mount{}, NotThere(p, "%s is on %s, not on a drive mounted at %s", p.Dir(), m.Point, p.Base)
	}
	return m, nil
}

// OnDrive is the mount of p's drive when it holds the filesystem uuid
// names. On the system drive an empty uuid takes the filesystem there.
func OnDrive(ms []Mount, p Place, uuid string) (Mount, error) {
	m, err := DriveMount(ms, p)
	if err != nil {
		return Mount{}, err
	}
	if p.System && uuid == "" {
		return m, nil
	}
	got, err := FSUUID(m.Source)
	if err != nil {
		return Mount{}, NotThere(p, "%v", err)
	}
	if uuid == "" || !strings.EqualFold(got, uuid) {
		return Mount{}, NotThere(p, "%s holds filesystem %s, not %q", m.Point, got, uuid)
	}
	return m, nil
}

// NotThere is the refusal for p's drive missing or holding another
// filesystem: the game drive isn't connected, or the system drive lost
// the files.
func NotThere(p Place, format string, args ...any) error {
	if p.System {
		return refuse(CodeFilesMissing, format, args...)
	}
	return refuse(CodeNotConnected, format, args...)
}

// FSUUID is the UUID of the filesystem on source: the name of the
// /dev/disk/by-uuid link that leads to the same device.
func FSUUID(source string) (string, error) {
	dev := resolve(source)
	ents, err := os.ReadDir(ByUUIDDir)
	if err != nil {
		return "", err
	}
	for _, e := range ents {
		if uuidRe.MatchString(e.Name()) && resolve(filepath.Join(ByUUIDDir, e.Name())) == dev {
			return e.Name(), nil
		}
	}
	return "", fmt.Errorf("no filesystem UUID for %s", source)
}

func resolve(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// WriteMarker writes p's marker, owned by uid:gid, through gamerfs. Its
// directory must exist.
func WriteMarker(p Place, uuid string, uid, gid int) error {
	return gamerfs.WriteFile(p.Base, path.Join(p.Rel, Marker), []byte(uuid+"\n"), 0o644, uid, gid)
}

// Free is the space an unprivileged user may still fill on the
// filesystem holding dir.
func Free(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}
