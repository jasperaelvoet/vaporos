package userapps

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// `vos apps cls-fix`: during an install run, the watcher that patches
// FitGirl's unarc.dll in the prefix's temp folders as the setup writes it
// (docs/CONTRACTS.md "Apps", Launch hook, FitGirl's unarc.dll; the patch
// itself is unarcfix.go). The CLS helpers beside it are left as they
// are: a helper names its file mappings Global\…, and its DLL takes the
// same Global\ from the setup (an Init_MapFile_ mapping), so the pair
// meets under Wine unchanged.

const (
	installLogRel = ".vaporos/install.log"
	maxInstallLog = 64 << 10
	maxTempNames  = 4096
)

// Timing and places of the watcher (variables for tests).
var (
	clsPoll   = 500 * time.Millisecond
	clsLife   = 12 * time.Hour
	clsSettle = time.Second // a file unchanged for this long is written
	clsAlone  = 3 * time.Second
	procDir   = "/proc"
	clsSelf   = os.Getpid
	clsNow    = time.Now
)

// clsTempDirs are where Wine's %TEMP% may be in a Proton prefix,
// relative to the root.
var clsTempDirs = []string{
	"pfx/drive_c/users/steamuser/AppData/Local/Temp",
	"pfx/drive_c/users/steamuser/Temp",
	"pfx/drive_c/windows/temp",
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

// clsFixer is one watcher's memory: the unarc.dll files it is done with,
// each as of its stamp.
type clsFixer struct {
	rootfd int
	log    *installLog
	wake   *tempWaker // nil: none
	done   map[string]fileStamp
}

func newClsFixer(rootfd int) *clsFixer {
	return &clsFixer{rootfd: rootfd, log: &installLog{rootfd: rootfd}, done: map[string]fileStamp{}}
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

// folder patches the unarc.dll in the folder dfd (rel from the root).
func (c *clsFixer) folder(dfd int, rel string) {
	names, _ := readNamesAt(dfd, maxTempNames)
	slices.Sort(names)
	for _, n := range names {
		if unarcRe.MatchString(n) {
			c.unarc(dfd, rel+"/"+n, n)
		}
	}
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

// procStat is pid's parent and start time (fields 4 and 22 of
// /proc/<pid>/stat), false when pid is gone or a zombie.
func procStat(pid int) (ppid int, start uint64, ok bool) {
	b, err := os.ReadFile(path.Join(procDir, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, 0, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return 0, 0, false
	}
	ppid, err = strconv.Atoi(f[1])
	if err != nil {
		return 0, 0, false
	}
	start, err = strconv.ParseUint(f[19], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return ppid, start, true
}

// procStart is pid's start time, false when pid is gone or a zombie.
func procStart(pid int) (uint64, bool) {
	_, start, ok := procStat(pid)
	return start, ok
}

// otherChildren counts pid's running children other than self; false
// when /proc cannot be listed.
func otherChildren(pid, self int) (int, bool) {
	ents, err := os.ReadDir(procDir)
	if err != nil {
		return 0, false
	}
	n := 0
	for _, e := range ents {
		c, err := strconv.Atoi(e.Name())
		if err != nil || c == self {
			continue
		}
		if ppid, _, ok := procStat(c); ok && ppid == pid {
			n++
		}
	}
	return n, true
}

// leftAlone tells when the watcher is all that is left of the run. Steam
// starts a tile under its reaper, which adopts every process of the run,
// this watcher too, and ends only once all of them have: the watcher
// would keep the tile running until clsLife. So once pid has had another
// child and has had none for clsAlone, the run is over.
type leftAlone struct {
	pid, self int
	seen      bool
	checked   time.Time
	since     time.Time
}

func (l *leftAlone) over() bool {
	now := clsNow()
	if now.Sub(l.checked) < clsPoll {
		return false
	}
	l.checked = now
	n, ok := otherChildren(l.pid, l.self)
	switch {
	case !ok:
		l.since = time.Time{}
	case n > 0:
		l.seen, l.since = true, time.Time{}
	case !l.seen:
	case l.since.IsZero():
		l.since = now
	default:
		return now.Sub(l.since) >= clsAlone
	}
	return false
}

// clsFix is `vos apps cls-fix`: it patches unarc.dll in p's root every
// clsPoll, and as soon as a temp folder changes, until
// pid is gone (or was reused), only this process is left beneath it,
// clsLife passed or ctx ends.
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
	alone := leftAlone{pid: pid, self: clsSelf()}
	for {
		if s, ok := procStart(pid); !ok || s != start || clsNow().After(until) || alone.over() {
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
