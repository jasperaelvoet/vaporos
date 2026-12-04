package userapps

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// Unpack's bounds (docs/CONTRACTS.md "Apps", *Unpack*).
const (
	maxZipEntries = 100000
	zipSlack      = 64 << 30 // what a zip may grow beyond 4× its size
	unpackPrefix  = ".unpack-"
	// spaceEvery is how often, in bytes written, unpack looks at the
	// drive's free space.
	spaceEvery = 256 << 20
)

// UnpackProgress is a line `vos apps unpack` writes to stderr while it
// works.
type UnpackProgress struct {
	Bytes int64 `json:"bytes"`
	Total int64 `json:"total"`
}

// progressEvery throttles the progress lines.
var progressEvery = 250 * time.Millisecond

// unpackFree is the free space unpack goes by (a seam for tests).
var unpackFree = freeAt

type zipEntry struct {
	f     *zip.File
	parts []string
	dir   bool
}

// planZip checks every entry before anything is written: what is kept,
// in order, and the bytes the files declare.
func planZip(files []*zip.File) ([]zipEntry, uint64, error) {
	if len(files) > maxZipEntries {
		return nil, 0, jobFail(ErrBadArchive, "more than %d entries", maxZipEntries)
	}
	type seenPath struct {
		exact string
		dir   bool
	}
	seen := map[string]seenPath{}
	claim := func(p string, dir bool) error {
		k := foldKey(p)
		if s, ok := seen[k]; ok {
			if s.exact != p || !s.dir || !dir {
				return jobFail(ErrBadArchive, "%q is in the zip twice, case aside", p)
			}
			return nil
		}
		seen[k] = seenPath{exact: p, dir: dir}
		return nil
	}
	var out []zipEntry
	var total uint64
	for _, f := range files {
		name := f.Name
		if !utf8.ValidString(name) {
			name = cp437(name)
		}
		// Older Windows tools write \ between folders.
		name = strings.ReplaceAll(name, `\`, "/")
		dir := strings.HasSuffix(name, "/") || f.Mode().IsDir()
		name = strings.TrimSuffix(name, "/")
		if strings.HasPrefix(name, "/") || name == "" {
			return nil, 0, jobFail(ErrBadArchive, "the entry %q is absolute", f.Name)
		}
		parts := strings.Split(name, "/")
		skip := false
		for _, c := range parts {
			if c == ".." {
				return nil, 0, jobFail(ErrBadArchive, "the entry %q leaves its folder", f.Name)
			}
			if strings.HasPrefix(c, ".") {
				skip = true
			}
		}
		if skip || parts[0] == "__MACOSX" {
			continue
		}
		if f.Flags&0x1 != 0 {
			return nil, 0, jobFail(ErrBadArchive, "the entry %q is encrypted", f.Name)
		}
		if m := f.Mode(); m&(fs.ModeSymlink|fs.ModeDevice|fs.ModeCharDevice|fs.ModeNamedPipe|fs.ModeSocket|fs.ModeIrregular) != 0 {
			return nil, 0, jobFail(ErrBadArchive, "the entry %q is no file or folder (%v)", f.Name, m)
		}
		if !dir && f.Method != zip.Store && f.Method != zip.Deflate {
			return nil, 0, jobFail(ErrBadArchive, "the entry %q is compressed with method %d", f.Name, f.Method)
		}
		if err := CheckEntryPath(name); err != nil {
			return nil, 0, jobFail(ErrBadArchive, "%v", err)
		}
		for i := 1; i < len(parts); i++ {
			if err := claim(strings.Join(parts[:i], "/"), true); err != nil {
				return nil, 0, err
			}
		}
		if err := claim(name, dir); err != nil {
			return nil, 0, err
		}
		if !dir {
			if total+f.UncompressedSize64 < total {
				return nil, 0, jobFail(ErrBadArchive, "the zip declares too many bytes")
			}
			total += f.UncompressedSize64
		}
		out = append(out, zipEntry{f: f, parts: parts, dir: dir})
	}
	return out, total, nil
}

// unpacker writes one zip's entries below a fresh folder.
type unpacker struct {
	ctx      context.Context
	tmpfd    int
	reserve  int64
	total    int64
	written  int64
	checked  int64 // written at the last look at the free space
	progress io.Writer
	lastLine time.Time
}

// unpack extracts the zip rel in the root p's files/ into files/<its name
// less .zip>, as vapor, then deletes the zip.
func unpack(ctx context.Context, p gamedrive.Place, rel string, progress io.Writer) error {
	rootfd, err := openPlaceDir(p)
	if err != nil {
		return jobFail(ErrUnpackFailed, "%v", err)
	}
	defer unix.Close(rootfd)
	filesfd, err := unix.Openat(rootfd, "files", atDirFlags, 0)
	if err != nil {
		return jobFail(ErrUnpackFailed, "open files: %v", err)
	}
	defer unix.Close(filesfd)
	var st unix.Stat_t
	if err := unix.Fstat(filesfd, &st); err != nil {
		return jobFail(ErrUnpackFailed, "%v", err)
	}
	dev := uint64(st.Dev)
	// What a run cut short left.
	if names, err := readNamesAt(filesfd, maxFoldNames); err == nil {
		for _, n := range names {
			if strings.HasPrefix(n, unpackPrefix) {
				removeTreeAt(context.WithoutCancel(ctx), filesfd, n, dev)
			}
		}
	}

	zdir, zname := path.Split(rel)
	zdirfd, err := openDirAt(filesfd, strings.TrimSuffix(zdir, "/"))
	if err != nil {
		return jobFail(ErrUnpackFailed, "%v", err)
	}
	defer unix.Close(zdirfd)
	zfd, err := unix.Openat(zdirfd, zname, atReadFlags, 0)
	if err != nil {
		return jobFail(ErrUnpackFailed, "open %s: %v", rel, err)
	}
	zf := os.NewFile(uintptr(zfd), rel)
	defer zf.Close()
	fi, err := zf.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return jobFail(ErrUnpackFailed, "%s is not a regular file", rel)
	}
	zr, err := zip.NewReader(zf, fi.Size())
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return jobFail(ErrBadArchive, "%v", err)
	}
	entries, declared, err := planZip(zr.File)
	if err != nil {
		return err
	}
	if bound := 4*uint64(fi.Size()) + zipSlack; declared > bound {
		return jobFail(ErrBadArchive, "the zip declares %d bytes, more than %d", declared, bound)
	}
	reserve := Reserve(p.System)
	if free := unpackFree(filesfd); int64(declared) > free-reserve {
		return jobFail(ErrNoSpace, "the zip holds %d bytes; the drive has %d free, %d of them kept free", declared, free, reserve)
	}

	tmp := unpackPrefix + randomName()
	if err := unix.Mkdirat(filesfd, tmp, 0o755); err != nil {
		return jobFail(ErrUnpackFailed, "mkdir %s: %v", tmp, err)
	}
	tmpfd, err := unix.Openat(filesfd, tmp, atDirFlags, 0)
	if err != nil {
		removeTreeAt(context.WithoutCancel(ctx), filesfd, tmp, dev)
		return jobFail(ErrUnpackFailed, "%v", err)
	}
	unix.Fchmod(tmpfd, 0o755)
	u := &unpacker{ctx: ctx, tmpfd: tmpfd, reserve: reserve, total: int64(declared), progress: progress}
	err = u.run(entries)
	unix.Close(tmpfd)
	if err == nil {
		// The zip goes only once what came out of it is on the disk.
		unix.Sync()
		err = u.finish(filesfd, zdirfd, tmp, zname)
	}
	if err != nil {
		removeTreeAt(context.WithoutCancel(ctx), filesfd, tmp, dev)
		return err
	}
	return nil
}

func (u *unpacker) run(entries []zipEntry) error {
	u.line(true)
	var dirTimes []zipEntry
	for _, e := range entries {
		if err := u.ctx.Err(); err != nil {
			return jobFail(ErrUnpackFailed, "%v", err)
		}
		if e.dir {
			fd, err := u.dirs(e.parts)
			if err != nil {
				return err
			}
			unix.Close(fd)
			dirTimes = append(dirTimes, e)
			continue
		}
		if err := u.file(e); err != nil {
			return err
		}
	}
	// Folders last, deepest first: writing into a folder sets its time.
	for i := len(dirTimes) - 1; i >= 0; i-- {
		e := dirTimes[i]
		fd, err := u.dirs(e.parts[:len(e.parts)-1])
		if err != nil {
			continue
		}
		setTime(fd, e.parts[len(e.parts)-1], e.f.Modified)
		unix.Close(fd)
	}
	u.line(true)
	return nil
}

// dirs opens (making what is missing) the folders parts below tmpfd.
func (u *unpacker) dirs(parts []string) (int, error) {
	fd, err := unix.Dup(u.tmpfd)
	if err != nil {
		return -1, jobFail(ErrUnpackFailed, "%v", err)
	}
	unix.CloseOnExec(fd)
	for _, name := range parts {
		next, err := unix.Openat(fd, name, atDirFlags, 0)
		if errors.Is(err, unix.ENOENT) {
			if err = unix.Mkdirat(fd, name, 0o755); err == nil {
				if next, err = unix.Openat(fd, name, atDirFlags, 0); err == nil {
					unix.Fchmod(next, 0o755)
				}
			}
		}
		unix.Close(fd)
		if err != nil {
			return -1, writeFail(name, err)
		}
		fd = next
	}
	return fd, nil
}

// file writes one entry, 0644, at most the bytes it declares.
func (u *unpacker) file(e zipEntry) error {
	pfd, err := u.dirs(e.parts[:len(e.parts)-1])
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	name := e.parts[len(e.parts)-1]
	fd, err := unix.Openat(pfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return writeFail(name, err)
	}
	unix.Fchmod(fd, 0o644)
	out := os.NewFile(uintptr(fd), name)
	defer out.Close()
	rc, err := e.f.Open()
	if err != nil {
		return jobFail(ErrBadArchive, "%s: %v", e.f.Name, err)
	}
	defer rc.Close()
	in := io.LimitReader(rc, int64(e.f.UncompressedSize64)+1)
	buf := make([]byte, 1<<20)
	var n int64
	for {
		if err := u.ctx.Err(); err != nil {
			return jobFail(ErrUnpackFailed, "%v", err)
		}
		k, rerr := in.Read(buf)
		if k > 0 {
			if _, err := out.Write(buf[:k]); err != nil {
				return writeFail(name, err)
			}
			n += int64(k)
			u.written += int64(k)
			if n > int64(e.f.UncompressedSize64) {
				return jobFail(ErrBadArchive, "%s holds more than the %d bytes it declares", e.f.Name, e.f.UncompressedSize64)
			}
			if err := u.space(); err != nil {
				return err
			}
			u.line(false)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return jobFail(ErrBadArchive, "%s: %v", e.f.Name, rerr)
		}
	}
	if err := out.Close(); err != nil {
		return writeFail(name, err)
	}
	setTime(pfd, name, e.f.Modified)
	return nil
}

// space fails with no-space once the drive has less than the reserve
// left; it looks every spaceEvery bytes.
func (u *unpacker) space() error {
	if u.written-u.checked < spaceEvery {
		return nil
	}
	u.checked = u.written
	if free := unpackFree(u.tmpfd); free < u.reserve {
		return jobFail(ErrNoSpace, "%d bytes left on the drive, less than the %d it keeps free", free, u.reserve)
	}
	return nil
}

func (u *unpacker) line(force bool) {
	if u.progress == nil || (!force && time.Since(u.lastLine) < progressEvery) {
		return
	}
	u.lastLine = time.Now()
	printLine(u.progress, UnpackProgress{Bytes: u.written, Total: u.total})
}

// finish moves the unpacked folder to its name and deletes the zip.
func (u *unpacker) finish(filesfd, zdirfd int, tmp, zname string) error {
	dest := unpackedName(zname)
	// A run cut short between the rename and the zip's removal left it.
	if _, err := lstatAt(filesfd, dest); err == nil {
		var st unix.Stat_t
		unix.Fstat(filesfd, &st)
		if err := removeTreeAt(context.WithoutCancel(u.ctx), filesfd, dest, uint64(st.Dev)); err != nil {
			return jobFail(ErrUnpackFailed, "%v", err)
		}
	}
	if err := unix.Renameat(filesfd, tmp, filesfd, dest); err != nil {
		return jobFail(ErrUnpackFailed, "rename to %s: %v", dest, err)
	}
	unix.Fsync(filesfd)
	if err := unix.Unlinkat(zdirfd, zname, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return jobFail(ErrUnpackFailed, "remove the zip: %v", err)
	}
	unix.Fsync(zdirfd)
	return nil
}

// unpackedName is the folder a zip unpacks to: its name less .zip.
func unpackedName(zname string) string {
	name := zname
	if IsZip(name) {
		name = name[:len(name)-len(".zip")]
	}
	name = strings.TrimRight(name, " .")
	if !validComponent(name) || foldKey(name) == foldKey(zname) {
		return "unpacked"
	}
	return name
}

func writeFail(name string, err error) error {
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return jobFail(ErrNoSpace, "%s: %v", name, err)
	}
	return jobFail(ErrUnpackFailed, "%s: %v", name, err)
}

func setTime(dfd int, name string, t time.Time) {
	if t.IsZero() {
		return
	}
	ts := unix.NsecToTimespec(t.UnixNano())
	unix.UtimesNanoAt(dfd, name, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}

// freeAt is the bytes free to vapor on the filesystem of fd.
func freeAt(fd int) int64 {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return 0
	}
	free := st.Bavail * uint64(st.Bsize)
	if free > 1<<62 {
		return 1 << 62
	}
	return int64(free)
}

func randomName() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// cp437 reads a zip name without the UTF-8 flag as the zip format says:
// code page 437.
func cp437(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x80 {
			b.WriteByte(c)
			continue
		}
		b.WriteRune(cp437High[c-0x80])
	}
	return b.String()
}

var cp437High = []rune("ÇüéâäàåçêëèïîìÄÅÉæÆôöòûùÿÖÜ¢£¥₧ƒáíóúñÑªº¿⌐¬½¼¡«»░▒▓│┤╡╢╖╕╣║╗╝╜╛┐└┴┬├─┼╞╟╚╔╩╦╠═╬╧╨╤╥╙╘╒╓╫╪┘┌█▄▌▐▀αßΓπΣσµτΦΘΩδ∞φε∩≡±≥≤⌠⌡÷≈°∙·√ⁿ²■ ")
