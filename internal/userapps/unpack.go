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
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// Unpack's bounds (docs/CONTRACTS.md "Apps", *Unpack*).
const (
	maxZipEntries = 100000
	zipSlack      = 64 << 30 // what an archive may grow beyond 4× its size
	unpackPrefix  = ".unpack-"
	// maxNameBytes bounds the names an archive's entries hold, skipped
	// ones included; maxDirs the folders it makes.
	maxNameBytes = 64 << 20
	maxDirs      = 200000
)

// UnpackProgress is a line `vos apps unpack` writes to stderr while it
// works: bytes of total, or with total 0 the bytes written so far.
type UnpackProgress struct {
	Bytes int64 `json:"bytes"`
	Total int64 `json:"total"`
}

// UnpackResult is the line `vos apps unpack` and `vos apps installers`
// print: the bytes of the files written, and for a setup's archive the
// installers found in setup/, best first.
type UnpackResult struct {
	Bytes      int64    `json:"bytes"`
	Installers []string `json:"installers,omitzero"`
}

// progressEvery throttles the progress lines.
var progressEvery = 250 * time.Millisecond

// spaceEvery is how often, in bytes written, unpack looks at the
// drive's free space (a seam for tests).
var spaceEvery int64 = 256 << 20

// unpackFree is the free space unpack goes by (a seam for tests).
var unpackFree = freeAt

// clock is now for the times unpack sets (a seam for tests).
var clock = time.Now

type zipEntry struct {
	f     *zip.File
	parts []string
	dir   bool
}

type seenPath struct {
	exact string
	dir   bool
}

// claims are the paths an unpack holds, case aside, and its bounds on
// names and folders.
type claims struct {
	seen  map[string]seenPath
	dirs  int
	names int64
}

// name counts an entry's name, kept or skipped, against maxNameBytes.
func (c *claims) name(n string) error {
	if c.names += int64(len(n)); c.names > maxNameBytes {
		return jobFail(ErrBadArchive, "the names take more than %d bytes", maxNameBytes)
	}
	return nil
}

// claim takes p, a file or a folder: a folder may come again, a file
// never, and no two paths are the same case aside.
func (c *claims) claim(p string, dir bool) error {
	if c.seen == nil {
		c.seen = map[string]seenPath{}
	}
	k := foldKey(p)
	if s, ok := c.seen[k]; ok {
		if s.exact != p || !s.dir || !dir {
			return jobFail(ErrBadArchive, "%q is in the archive twice, case aside, or is a file and a folder", p)
		}
		return nil
	}
	if dir {
		if c.dirs++; c.dirs > maxDirs {
			return jobFail(ErrBadArchive, "more than %d folders", maxDirs)
		}
	}
	c.seen[k] = seenPath{exact: p, dir: dir}
	return nil
}

// path claims each folder above parts and then parts itself.
func (c *claims) path(parts []string, dir bool) error {
	for i := 1; i < len(parts); i++ {
		if err := c.claim(strings.Join(parts[:i], "/"), true); err != nil {
			return err
		}
	}
	return c.claim(strings.Join(parts, "/"), dir)
}

// entryName is an archive entry's name with \ between folders, no
// leading ./ and no trailing /, and whether it names a folder.
func entryName(name string) (string, bool) {
	name = strings.ReplaceAll(name, `\`, "/")
	for strings.HasPrefix(name, "./") {
		name = strings.TrimLeft(name[2:], "/")
	}
	dir := strings.HasSuffix(name, "/")
	return strings.TrimRight(name, "/"), dir
}

// entryParts checks an entry's name: never absolute or leaving its
// folder; skip says a dot component or __MACOSX/ leaves it out.
func entryParts(orig, name string) (parts []string, skip bool, err error) {
	if strings.HasPrefix(orig, "/") || strings.HasPrefix(name, "/") || (len(name) > 1 && name[1] == ':') {
		return nil, false, jobFail(ErrBadArchive, "the entry %q is absolute", orig)
	}
	parts = strings.Split(name, "/")
	for _, c := range parts {
		if c == ".." {
			return nil, false, jobFail(ErrBadArchive, "the entry %q leaves its folder", orig)
		}
		if strings.HasPrefix(c, ".") {
			skip = true
		}
	}
	return parts, skip || parts[0] == "__MACOSX", nil
}

// planZip checks every entry before anything is written: what is kept,
// in order, and the bytes the files declare.
func planZip(files []*zip.File) ([]zipEntry, uint64, error) {
	if len(files) > maxZipEntries {
		return nil, 0, jobFail(ErrBadArchive, "more than %d entries", maxZipEntries)
	}
	var c claims
	var out []zipEntry
	var total uint64
	for _, f := range files {
		name := f.Name
		if !utf8.ValidString(name) {
			name = cp437(name)
		}
		if err := c.name(name); err != nil {
			return nil, 0, err
		}
		name, dir := entryName(name)
		dir = dir || f.Mode().IsDir()
		if name == "" {
			if strings.HasPrefix(f.Name, "/") {
				return nil, 0, jobFail(ErrBadArchive, "the entry %q is absolute", f.Name)
			}
			continue
		}
		parts, skip, err := entryParts(f.Name, name)
		if err != nil {
			return nil, 0, err
		}
		if skip {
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
		if err := c.path(parts, dir); err != nil {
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

// goZip says Go's archive/zip reads every entry: stored or deflated.
// Any other method goes through bsdtar.
func goZip(files []*zip.File) bool {
	for _, f := range files {
		if f.Method != zip.Store && f.Method != zip.Deflate && !strings.HasSuffix(f.Name, "/") {
			return false
		}
	}
	return true
}

// unpacker writes one archive's entries below a fresh folder.
type unpacker struct {
	ctx      context.Context
	tmpfd    int
	reserve  int64
	total    int64        // the progress lines' total, 0 for "so far"
	written  atomic.Int64 // bytes of the files written
	read     int64        // bytes taken from the archive's stream
	limit    int64        // at most 4× the archive + zipSlack of them
	checked  int64        // written at the last look at the free space
	progress io.Writer
	lastLine time.Time
	claims   claims
	files    []File            // the regular files written, below the folder
	exact    map[string]string // their paths, by foldKey
	dirTimes []dirTime
}

type dirTime struct {
	parts []string
	t     time.Time
}

// unpack extracts the archive rel in the root p's files/ into
// files/<its name less its extension>, or for a setup's archive into
// files/setup (its one top folder dropped), as vapor, then deletes the
// archive.
func unpack(ctx context.Context, p gamedrive.Place, rel string, setup bool, progress io.Writer) (UnpackResult, error) {
	rootfd, err := openPlaceDir(p)
	if err != nil {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
	}
	defer unix.Close(rootfd)
	filesfd, err := unix.Openat(rootfd, filesDir, atDirFlags, 0)
	if err != nil {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "open files: %v", err)
	}
	defer unix.Close(filesfd)
	var st unix.Stat_t
	if err := unix.Fstat(filesfd, &st); err != nil {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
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
		return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
	}
	defer unix.Close(zdirfd)
	zfd, err := unix.Openat(zdirfd, zname, atReadFlags, 0)
	if err != nil {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "open %s: %v", rel, err)
	}
	zf := os.NewFile(uintptr(zfd), rel)
	defer zf.Close()
	fi, err := zf.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "%s is not a regular file", rel)
	}
	size := fi.Size()
	kind, err := sniff(zf, size, archiveExt(zname))
	if err != nil {
		return UnpackResult{}, err
	}

	reserve := Reserve(p.System)
	var entries []zipEntry
	viaGo := false
	if kind.ext == ".zip" {
		zr, err := zip.NewReader(zf, size)
		if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
			return UnpackResult{}, jobFail(ErrBadArchive, "%v", err)
		}
		if viaGo = goZip(zr.File); viaGo {
			var declared uint64
			if entries, declared, err = planZip(zr.File); err != nil {
				return UnpackResult{}, err
			}
			if bound := 4*uint64(size) + zipSlack; declared > bound {
				return UnpackResult{}, jobFail(ErrBadArchive, "the zip declares %d bytes, more than %d", declared, bound)
			}
			if free := unpackFree(filesfd); int64(declared) > free-reserve {
				return UnpackResult{}, jobFail(ErrNoSpace, "the zip holds %d bytes; the drive has %d free, %d of them kept free", declared, free, reserve)
			}
		}
	}

	tmp := unpackPrefix + randomName()
	if err := unix.Mkdirat(filesfd, tmp, 0o755); err != nil {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "mkdir %s: %v", tmp, err)
	}
	tmpfd, err := unix.Openat(filesfd, tmp, atDirFlags, 0)
	if err != nil {
		removeTreeAt(context.WithoutCancel(ctx), filesfd, tmp, dev)
		return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
	}
	unix.Fchmod(tmpfd, 0o755)
	u := &unpacker{ctx: ctx, tmpfd: tmpfd, reserve: reserve, limit: 4*size + zipSlack, progress: progress,
		exact: map[string]string{}}
	if viaGo {
		for _, e := range entries {
			if !e.dir {
				u.total += int64(e.f.UncompressedSize64)
			}
		}
		err = u.runZip(entries)
	} else {
		err = u.viaBsdtar(zf, size, kind.ext == ".zip")
	}
	if err == nil && kind.nsr && 2*u.written.Load() < size {
		// A UDF disc whose ISO 9660 side is a stub: most of it was not
		// read.
		err = jobFail(ErrUDFDisc, "a UDF disc: %d of its %d bytes were read", u.written.Load(), size)
	}
	var res UnpackResult
	if err == nil {
		// The archive goes only once what came out of it is on the disk.
		unix.Sync()
		res, err = u.finish(filesfd, zdirfd, tmp, zname, setup)
	}
	unix.Close(tmpfd)
	if err != nil {
		removeTreeAt(context.WithoutCancel(ctx), filesfd, tmp, dev)
		return UnpackResult{}, err
	}
	return res, nil
}

func (u *unpacker) runZip(entries []zipEntry) error {
	u.line(true)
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
			u.dirTimes = append(u.dirTimes, dirTime{e.parts, e.f.Modified})
			continue
		}
		rc, err := e.f.Open()
		if err != nil {
			return jobFail(ErrBadArchive, "%s: %v", e.f.Name, err)
		}
		err = u.file(e.parts, rc, int64(e.f.UncompressedSize64), e.f.Modified, true)
		rc.Close()
		if err != nil {
			return err
		}
	}
	u.setDirTimes()
	u.line(true)
	return nil
}

// setDirTimes sets the folders' times last, deepest first: writing into
// a folder sets its time.
func (u *unpacker) setDirTimes() {
	for i := len(u.dirTimes) - 1; i >= 0; i-- {
		e := u.dirTimes[i]
		fd, err := u.dirs(e.parts[:len(e.parts)-1])
		if err != nil {
			continue
		}
		setTime(fd, e.parts[len(e.parts)-1], e.t)
		unix.Close(fd)
	}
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

// file writes one file, 0644, from r, which must hold exactly size
// bytes: more is bad-archive, and so is less when exact.
func (u *unpacker) file(parts []string, r io.Reader, size int64, mtime time.Time, exact bool) error {
	pfd, err := u.dirs(parts[:len(parts)-1])
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	name := parts[len(parts)-1]
	shown := strings.Join(parts, "/")
	fd, err := unix.Openat(pfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return writeFail(name, err)
	}
	unix.Fchmod(fd, 0o644)
	out := os.NewFile(uintptr(fd), name)
	defer out.Close()
	in := io.LimitReader(r, size+1)
	buf := make([]byte, 1<<20)
	var n int64
	for {
		if err := u.ctx.Err(); err != nil {
			return jobFail(ErrUnpackFailed, "%v", err)
		}
		k, rerr := in.Read(buf)
		if k > 0 {
			if n += int64(k); n > size {
				return jobFail(ErrBadArchive, "%s holds more than the %d bytes it declares", shown, size)
			}
			if _, err := out.Write(buf[:k]); err != nil {
				return writeFail(name, err)
			}
			u.written.Add(int64(k))
			if err := u.space(); err != nil {
				return err
			}
			u.line(false)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return jobFail(ErrBadArchive, "%s: %v", shown, rerr)
		}
	}
	if exact && n != size {
		return jobFail(ErrBadArchive, "%s holds %d of the %d bytes it declares", shown, n, size)
	}
	if err := out.Close(); err != nil {
		return writeFail(name, err)
	}
	setTime(pfd, name, mtime)
	p := strings.Join(parts, "/")
	u.files = append(u.files, File{Path: p, Size: n})
	u.exact[foldKey(p)] = p
	return nil
}

// space fails with no-space once the drive has less than the reserve
// left; it looks every spaceEvery bytes.
func (u *unpacker) space() error {
	w := u.written.Load()
	if w-u.checked < spaceEvery {
		return nil
	}
	u.checked = w
	if free := unpackFree(u.tmpfd); free < u.reserve {
		return jobFail(ErrNoSpace, "%d bytes left on the drive, less than the %d it keeps free", free, u.reserve)
	}
	return nil
}

// line prints the Go path's progress: bytes written of what the zip
// declares.
func (u *unpacker) line(force bool) {
	if u.progress == nil || u.total == 0 || (!force && time.Since(u.lastLine) < progressEvery) {
		return
	}
	u.lastLine = time.Now()
	printLine(u.progress, UnpackProgress{Bytes: u.written.Load(), Total: u.total})
}

// finish moves the unpacked folder to its name (a setup's to setup/,
// without the one folder that holds everything) and deletes the archive.
func (u *unpacker) finish(filesfd, zdirfd int, tmp, zname string, setup bool) (UnpackResult, error) {
	dest := unpackedName(zname)
	if setup {
		dest = setupDir
	}
	// A run cut short between the rename and the archive's removal left it.
	if _, err := lstatAt(filesfd, dest); err == nil {
		var st unix.Stat_t
		unix.Fstat(filesfd, &st)
		if err := removeTreeAt(context.WithoutCancel(u.ctx), filesfd, dest, uint64(st.Dev)); err != nil {
			return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
		}
	}
	files := u.files
	moved := false
	if setup {
		if names, err := readNamesAt(u.tmpfd, 2); err == nil && len(names) == 1 {
			if st, err := lstatAt(u.tmpfd, names[0]); err == nil && isDirStat(&st) {
				if err := unix.Renameat(u.tmpfd, names[0], filesfd, dest); err != nil {
					return UnpackResult{}, jobFail(ErrUnpackFailed, "rename to %s: %v", dest, err)
				}
				unix.Unlinkat(filesfd, tmp, unix.AT_REMOVEDIR)
				files = make([]File, len(u.files))
				for i, f := range u.files {
					_, rest, _ := strings.Cut(f.Path, "/")
					files[i] = File{Path: rest, Size: f.Size}
				}
				moved = true
			}
		}
	}
	if !moved {
		if err := unix.Renameat(filesfd, tmp, filesfd, dest); err != nil {
			return UnpackResult{}, jobFail(ErrUnpackFailed, "rename to %s: %v", dest, err)
		}
	}
	unix.Fsync(filesfd)
	if err := unix.Unlinkat(zdirfd, zname, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "remove the archive: %v", err)
	}
	unix.Fsync(zdirfd)
	res := UnpackResult{Bytes: u.written.Load()}
	if setup {
		list := make([]File, 0, len(files))
		for _, f := range files {
			list = append(list, File{Path: setupDir + "/" + f.Path, Size: f.Size})
		}
		res.Installers = RankInstallers(SourceInstallerArchive, list)
	}
	return res, nil
}

// unpackedName is the folder an archive unpacks to: its name less its
// extension and a .partN, trailing spaces and dots dropped.
func unpackedName(zname string) string {
	name := zname
	if ext := archiveExt(name); ext != "" {
		name = name[:len(name)-len(ext)]
	}
	name = partSuffixRe.ReplaceAllString(name, "")
	name = strings.TrimRight(name, " .")
	if !validComponent(name) || foldKey(name) == foldKey(zname) {
		return "unpacked"
	}
	return name
}

// partSuffixRe is a .partN a set's first archive keeps once its
// extension is gone.
var partSuffixRe = regexp.MustCompile(`(?i)\.part\d+$`)

func writeFail(name string, err error) error {
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return jobFail(ErrNoSpace, "%s: %v", name, err)
	}
	return jobFail(ErrUnpackFailed, "%s: %v", name, err)
}

// setTime sets name's times to t, never later than now.
func setTime(dfd int, name string, t time.Time) {
	if t.IsZero() {
		return
	}
	if now := clock(); t.After(now) {
		t = now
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

// listInstallers is `vos apps installers`: the installers in files/setup
// of the files place p, best first, and the bytes of every regular file
// there, walked on descriptors without following a symlink.
func listInstallers(ctx context.Context, p gamedrive.Place) (UnpackResult, error) {
	rootfd, err := openPlaceDir(p)
	if err != nil {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
	}
	defer unix.Close(rootfd)
	setupfd, err := openDirAt(rootfd, path.Join(filesDir, setupDir))
	if err != nil {
		return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
	}
	defer unix.Close(setupfd)
	var files []File
	var bytes int64
	left := maxZipEntries
	queue := []string{""}
	for len(queue) > 0 && left > 0 {
		if err := ctx.Err(); err != nil {
			return UnpackResult{}, jobFail(ErrUnpackFailed, "%v", err)
		}
		sub := queue[0]
		queue = queue[1:]
		fd, err := openDirAt(setupfd, sub)
		if err != nil {
			continue
		}
		names, _ := readNamesAt(fd, left)
		slices.Sort(names)
		for _, n := range names {
			if left--; left < 0 {
				break
			}
			if strings.HasPrefix(n, ".") {
				continue
			}
			st, err := lstatAt(fd, n)
			if err != nil {
				continue
			}
			rel := path.Join(sub, n)
			switch {
			case isRegStat(&st):
				bytes += st.Size
				files = append(files, File{Path: setupDir + "/" + rel, Size: st.Size})
			case isDirStat(&st) && strings.Count(rel, "/") < maxTreeDepth:
				queue = append(queue, rel)
			}
		}
		unix.Close(fd)
	}
	return UnpackResult{Bytes: bytes, Installers: RankInstallers(SourceInstallerArchive, files)}, nil
}
