package userapps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// `vos apps cls-fix`: during an install run, the FitGirl CLS helpers in
// the prefix's temp folders get the names of their DLLs' file mappings
// (docs/CONTRACTS.md "Apps", Launch hook, FitGirl's CLS helpers). Inno
// writes a pack's CLS-<m>.dll and its cls-<m>_x64/_x86.exe helpers into
// %TEMP%\is-<…>.tmp\ when the setup starts; in some packs the helper
// creates Global\Read_MapFile_<…> while the DLL opens Read_MapFile_<…>,
// one object on Windows and two under Wine, so the unpack fails with
// Unarc's -11. Blanking the helper's standalone "Global\" string makes
// both open the same name.

const (
	installLogRel = ".vaporos/install.log"
	maxInstallLog = 64 << 10
	maxClsDLL     = 16 << 20
	maxClsHelper  = 32 << 20
	maxTempNames  = 4096
)

// Timing and places of the watcher (variables for tests).
var (
	clsPoll   = 500 * time.Millisecond
	clsLife   = 12 * time.Hour
	clsSettle = time.Second // a file unchanged for this long is written
	procDir   = "/proc"
	clsNow    = time.Now
)

// clsTempDirs are where Wine's %TEMP% may be in a Proton prefix,
// relative to the root.
var clsTempDirs = []string{
	"pfx/drive_c/users/steamuser/AppData/Local/Temp",
	"pfx/drive_c/users/steamuser/Temp",
	"pfx/drive_c/windows/temp",
}

var (
	clsDLLRe    = regexp.MustCompile(`(?i)^cls-(.+)\.dll$`)
	clsHelperRe = regexp.MustCompile(`(?i)^cls-(.+)_x(?:64|86)\.exe$`)
	clsGlobal   = []byte("\x00Global\\\x00")
)

// clsOffsets are the offsets of the 'G' of each standalone "Global\"
// string in b: the bytes Global\ with a NUL before and a NUL after.
func clsOffsets(b []byte) []int64 {
	var offs []int64
	for i := 0; i < len(b); {
		j := bytes.Index(b[i:], clsGlobal)
		if j < 0 {
			break
		}
		offs = append(offs, int64(i+j+1))
		i += j + len(clsGlobal) - 1 // the closing NUL may open the next
	}
	return offs
}

// fileStamp tells a file's versions apart.
type fileStamp struct {
	dev, ino     uint64
	size         int64
	mtime, ctime int64
}

func stampOf(st *unix.Stat_t) fileStamp {
	return fileStamp{dev: uint64(st.Dev), ino: uint64(st.Ino), size: st.Size,
		mtime: st.Mtim.Nano(), ctime: st.Ctim.Nano()}
}

// settled reports whether st was last changed at least clsSettle ago:
// Inno may still be writing a newer one.
func settled(st *unix.Stat_t) bool {
	return clsNow().Sub(time.Unix(0, st.Ctim.Nano())) >= clsSettle
}

// clsFixer is one watcher's memory: the helpers it is done with and the
// DLLs it read, each as of its stamp.
type clsFixer struct {
	rootfd int
	log    *installLog
	wake   *tempWaker // nil: none
	done   map[string]fileStamp
	dlls   map[string]dllSeen
}

type dllSeen struct {
	stamp  fileStamp
	global bool
}

func newClsFixer(rootfd int) *clsFixer {
	return &clsFixer{rootfd: rootfd, log: &installLog{rootfd: rootfd},
		done: map[string]fileStamp{}, dlls: map[string]dllSeen{}}
}

// pass looks once in each temp folder and the folders directly in it.
func (c *clsFixer) pass() {
	for _, t := range clsTempDirs {
		tfd, err := openDirAt(c.rootfd, t)
		if err != nil {
			continue
		}
		c.wake.watch(tfd)
		c.folder(tfd, t)
		names, _ := readNamesAt(tfd, maxTempNames)
		slices.Sort(names)
		for _, n := range names {
			if st, err := lstatAt(tfd, n); err != nil || !isDirStat(&st) {
				continue
			}
			fd, err := unix.Openat(tfd, n, atDirFlags, 0)
			if err != nil {
				continue
			}
			c.wake.watch(fd)
			c.folder(fd, t+"/"+n)
			unix.Close(fd)
		}
		unix.Close(tfd)
	}
}

// folder patches the unarc.dll in the folder dfd (rel from the root) and
// the helpers whose DLL names its mapping without Global\.
func (c *clsFixer) folder(dfd int, rel string) {
	names, _ := readNamesAt(dfd, maxTempNames)
	slices.Sort(names)
	dlls, helpers := map[string][]string{}, map[string][]string{}
	for _, n := range names {
		if unarcRe.MatchString(n) {
			c.unarc(dfd, rel+"/"+n, n)
		} else if m := clsHelperRe.FindStringSubmatch(n); m != nil {
			helpers[strings.ToLower(m[1])] = append(helpers[strings.ToLower(m[1])], n)
		} else if m := clsDLLRe.FindStringSubmatch(n); m != nil {
			dlls[strings.ToLower(m[1])] = append(dlls[strings.ToLower(m[1])], n)
		}
	}
	for m, hs := range helpers {
		ds := dlls[m]
		if len(ds) == 0 {
			continue
		}
		mismatched := true
		for _, d := range ds {
			global, known := c.dllGlobal(dfd, rel+"/"+d, d)
			if !known || global {
				mismatched = false
			}
		}
		if !mismatched {
			continue
		}
		for _, h := range hs {
			c.helper(dfd, rel+"/"+h, h)
		}
	}
}

// dllGlobal reports whether the DLL name holds "Global\" anywhere; known
// is false while it cannot be judged (not a regular file of at most
// maxClsDLL, still being written, unreadable).
func (c *clsFixer) dllGlobal(dfd int, rel, name string) (global, known bool) {
	st, err := lstatAt(dfd, name)
	if err != nil || !isRegStat(&st) || st.Size > maxClsDLL || !settled(&st) {
		return false, false
	}
	stamp := stampOf(&st)
	if seen, ok := c.dlls[rel]; ok && seen.stamp == stamp {
		return seen.global, true
	}
	b, err := readAt(dfd, name, maxClsDLL)
	if err != nil {
		return false, false
	}
	c.dlls[rel] = dllSeen{stamp: stamp, global: bytes.Contains(b, []byte(`Global\`))}
	return c.dlls[rel].global, true
}

// helper blanks each standalone "Global\" in the helper name, in place,
// once: a helper it is done with is looked at again only once it changed.
func (c *clsFixer) helper(dfd int, rel, name string) {
	st, err := lstatAt(dfd, name)
	if err != nil || !isRegStat(&st) || st.Size > maxClsHelper || !settled(&st) {
		return
	}
	if c.done[rel] == stampOf(&st) {
		return
	}
	n, err := patchHelper(dfd, name, &st)
	var after unix.Stat_t
	if unix.Fstatat(dfd, name, &after, unix.AT_SYMLINK_NOFOLLOW) == nil {
		c.done[rel] = stampOf(&after)
	} else {
		c.done[rel] = stampOf(&st)
	}
	switch {
	case err != nil:
		c.log.line("cls-fix: %s: %v", rel, err)
	case n > 0:
		c.log.line("cls-fix: patched %s (%d Global\\ %s)", rel, n, plural(n, "string", "strings"))
	}
}

// patchHelper writes a NUL over the 'G' of each standalone "Global\" in
// name, opened without following a symlink relative to dfd, which must
// still be the file lstat saw.
func patchHelper(dfd int, name string, seen *unix.Stat_t) (int, error) {
	fd, err := unix.Openat(dfd, name, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, err
	}
	if !isRegStat(&st) || st.Ino != seen.Ino || st.Dev != seen.Dev || st.Size > maxClsHelper {
		return 0, errors.New("changed while it was opened")
	}
	b := make([]byte, st.Size)
	for off := 0; off < len(b); {
		n, err := unix.Pread(fd, b[off:], int64(off))
		if err != nil {
			return 0, err
		}
		if n == 0 {
			b = b[:off]
			break
		}
		off += n
	}
	offs := clsOffsets(b)
	for i, off := range offs {
		if _, err := unix.Pwrite(fd, []byte{0}, off); err != nil {
			return i, err
		}
	}
	return len(offs), nil
}

func plural(n int, one, more string) string {
	if n == 1 {
		return one
	}
	return more
}

// installLog appends lines to the root's .vaporos/install.log, at most
// maxInstallLog bytes, never following a symlink.
type installLog struct {
	rootfd int
	full   bool
}

func (l *installLog) line(format string, args ...any) {
	if l.full {
		return
	}
	text := clsNow().UTC().Format(time.RFC3339) + " " + fmt.Sprintf(format, args...) + "\n"
	dir, name := path.Split(installLogRel)
	dfd, err := openDirAt(l.rootfd, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat(dfd, name, unix.O_WRONLY|unix.O_APPEND|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0o644)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || !isRegStat(&st) {
		return
	}
	if st.Size+int64(len(text)) > maxInstallLog {
		l.full = true
		return
	}
	unix.Write(fd, []byte(text))
}

// procStart is pid's start time (field 22 of /proc/<pid>/stat), false
// when pid is gone or a zombie.
func procStart(pid int) (uint64, bool) {
	b, err := os.ReadFile(path.Join(procDir, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return 0, false
	}
	start, err := strconv.ParseUint(f[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return start, true
}

// clsFix is `vos apps cls-fix`: it patches unarc.dll and the helpers in
// p's root every clsPoll, and as soon as a temp folder changes, until
// pid is gone (or was reused), clsLife passed or ctx ends.
func clsFix(ctx context.Context, p gamedrive.Place, pid int) error {
	start, ok := procStart(pid)
	if !ok {
		return nil
	}
	rootfd, err := openPlaceDir(p)
	if err != nil {
		return err
	}
	defer unix.Close(rootfd)
	c := newClsFixer(rootfd)
	c.wake = newTempWaker()
	defer c.wake.close()
	until := clsNow().Add(clsLife)
	for {
		if s, ok := procStart(pid); !ok || s != start || clsNow().After(until) {
			return nil
		}
		c.pass()
		if !c.wake.wait(ctx, clsPoll) {
			return nil
		}
	}
}

// clsFixExe is the vos the hook starts the watcher from.
var clsFixExe = "/proc/self/exe"

// startClsFix starts `vos apps cls-fix --root root --watch <this pid>`
// detached: in a session of its own, in /, with /dev/null for stdin,
// stdout and stderr and only LC_ALL, never waited for. This process
// becomes the tile's command once the dispatcher execs it. A variable
// for tests.
var startClsFix = func(root string) error {
	cmd := exec.Command(clsFixExe, "apps", "cls-fix", "--root", root, "--watch", strconv.Itoa(os.Getpid()))
	cmd.Dir = "/"
	cmd.Env = []string{"LC_ALL=C.UTF-8"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
