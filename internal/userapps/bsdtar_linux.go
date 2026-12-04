//go:build linux

package userapps

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// selfExe is the vos the sandboxed bsdtar re-exec runs.
var selfExe = "/proc/self/exe"

// bsdtarCommand is `vos apps bsdtar` (`--zip` for a zip, which picks
// bsdtar's environment) with the archive as fd 3: stdin /dev/null, the
// environment only LC_ALL, in /, in a session of its own, killed with
// the thread that starts it.
func bsdtarCommand(ctx context.Context, archive *os.File, zip bool) *exec.Cmd {
	cmd := exec.CommandContext(ctx, selfExe)
	cmd.Args = []string{"vos", "apps", "bsdtar"}
	if zip {
		cmd.Args = append(cmd.Args, "--zip")
	}
	cmd.ExtraFiles = []*os.File{archive}
	cmd.Env = bsdtarEnv(false)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	return cmd
}

// sandboxWarning is the line vosd logs when the kernel has no Landlock,
// and so no bsdtar runs.
func sandboxWarning() string {
	if landlockABI() > 0 {
		return ""
	}
	return "Landlock is not available: bsdtar does not run without its sandbox"
}

// landlockABI is the kernel's Landlock ABI version, 0 without one.
func landlockABI() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(v)
}

// bsdtarMain is `vos apps bsdtar`: it confines itself (sandboxSelf) and
// execs bsdtar with its fixed command line and environment (a zip's with
// zip). It writes nothing to stderr.
func bsdtarMain(zip bool) int {
	if os.Geteuid() == 0 {
		return 2
	}
	runtime.LockOSThread()
	if !sandboxSelf() {
		return sandboxFailed
	}
	unix.Exec(bsdtarPath, bsdtarArgs, bsdtarEnv(zip))
	return sandboxFailed
}

// sandboxSelf confines this locked thread and what it execs: it bounds
// memory, descriptors and core files, sets no_new_privs, confines itself
// with Landlock to reading /usr, ld.so's cache and fd 3's file, and
// installs a seccomp filter that refuses sockets and ptrace. Without
// Landlock it refuses: libarchive then reads no archive at all.
func sandboxSelf() bool {
	for _, l := range []struct {
		res int
		max uint64
	}{{unix.RLIMIT_AS, 4 << 30}, {unix.RLIMIT_NOFILE, 64}, {unix.RLIMIT_CORE, 0}} {
		if err := unix.Setrlimit(l.res, &unix.Rlimit{Cur: l.max, Max: l.max}); err != nil {
			return false
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return false
	}
	abi := landlockABI()
	if abi == 0 || landlock(abi) != nil {
		return false
	}
	return seccomp() == nil
}

// seccomp installs a filter on this thread (kept across exec) that
// refuses socket, socketpair, connect, bind and ptrace with EPERM: Landlock
// does not mediate a pathname Unix socket, such as vapor's systemd or
// D-Bus. Another architecture's calls kill the process; amd64's x32
// calls are refused.
func seccomp() error {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return errors.New("no seccomp filter for " + runtime.GOARCH)
	}
	const (
		ld    = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		jeq   = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		jge   = unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K
		ret   = unix.BPF_RET | unix.BPF_K
		eperm = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	)
	prog := []unix.SockFilter{
		{Code: ld, K: 4}, // seccomp_data.arch
		{Code: jeq, Jt: 1, K: arch},
		{Code: ret, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: ld, K: 0}, // seccomp_data.nr
	}
	if runtime.GOARCH == "amd64" {
		prog = append(prog, unix.SockFilter{Code: jge, Jf: 1, K: 0x40000000}, unix.SockFilter{Code: ret, K: eperm})
	}
	for _, nr := range []uint32{unix.SYS_SOCKET, unix.SYS_SOCKETPAIR, unix.SYS_CONNECT, unix.SYS_BIND, unix.SYS_PTRACE} {
		prog = append(prog, unix.SockFilter{Code: jeq, Jf: 1, K: nr}, unix.SockFilter{Code: ret, K: eperm})
	}
	prog = append(prog, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&fprog)), 0, 0)
	runtime.KeepAlive(prog)
	return err
}

// landlock restricts this thread (and what it execs) to the rules: every
// filesystem access the ABI knows is handled, TCP bind and connect from
// ABI 4, the abstract socket and signal scopes from ABI 6. Accesses
// newer than ABI 6 are left unhandled, so a newer kernel never refuses
// the ruleset.
func landlock(abi int) error {
	fs := uint64(1<<13 - 1) // ABI 1: execute to make_sym
	if abi >= 2 {
		fs |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		fs |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		fs |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	attr := [3]uint64{fs}
	size := 8
	if abi >= 4 {
		attr[1], size = unix.LANDLOCK_ACCESS_NET_BIND_TCP|unix.LANDLOCK_ACCESS_NET_CONNECT_TCP, 16
	}
	if abi >= 6 {
		attr[2], size = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET|unix.LANDLOCK_SCOPE_SIGNAL, 24
	}
	rfd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr[0])), uintptr(size), 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return errno
	}
	defer unix.Close(int(rfd))
	add := func(fd int, access uint64) error {
		var rule [12]byte // struct landlock_path_beneath_attr, packed
		binary.NativeEndian.PutUint64(rule[:8], access)
		binary.NativeEndian.PutUint32(rule[8:], uint32(fd))
		_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, rfd, unix.LANDLOCK_RULE_PATH_BENEATH,
			uintptr(unsafe.Pointer(&rule[0])), 0, 0, 0)
		runtime.KeepAlive(&rule)
		if errno != 0 {
			return errno
		}
		return nil
	}
	usr, err := unix.Open("/usr", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(usr)
	if err := add(usr, unix.LANDLOCK_ACCESS_FS_EXECUTE|unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_READ_DIR); err != nil {
		return err
	}
	if cache, err := unix.Open("/etc/ld.so.cache", unix.O_PATH|unix.O_CLOEXEC, 0); err == nil {
		err = add(cache, unix.LANDLOCK_ACCESS_FS_READ_FILE)
		unix.Close(cache)
		if err != nil {
			return err
		}
	}
	if err := add(3, unix.LANDLOCK_ACCESS_FS_READ_FILE); err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, rfd, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

// readPos is how far process pid read the file dev/ino: the position of
// its own descriptor of it (not fd 3, the one it was given).
func readPos(pid int, dev, ino uint64) (int64, bool) {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	ents, err := os.ReadDir(filepath.Join(dir, "fd"))
	if err != nil {
		return 0, false
	}
	for _, e := range ents {
		if e.Name() == "3" {
			continue
		}
		var st unix.Stat_t
		if unix.Stat(filepath.Join(dir, "fd", e.Name()), &st) != nil || uint64(st.Dev) != dev || uint64(st.Ino) != ino {
			continue
		}
		f, err := os.Open(filepath.Join(dir, "fdinfo", e.Name()))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "pos:"); ok {
				if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
					f.Close()
					return n, true
				}
			}
		}
		f.Close()
	}
	return 0, false
}

// prioritize makes the unpack give way: the first the OOM killer takes,
// nice 10 and best-effort I/O priority 7 on each of its threads (and so
// on what they start).
func prioritize() {
	os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)
	tasks, _ := os.ReadDir("/proc/self/task")
	const ioprio = 2<<13 | 7 // IOPRIO_CLASS_BE, level 7
	for _, t := range tasks {
		tid, err := strconv.Atoi(t.Name())
		if err != nil {
			continue
		}
		unix.Setpriority(unix.PRIO_PROCESS, tid, 10)
		unix.Syscall(unix.SYS_IOPRIO_SET, 1, uintptr(tid), ioprio) // IOPRIO_WHO_PROCESS
	}
}

// prioritizeIdle makes a check of the files give way to everything: the
// first the OOM killer takes, nice 19 and the idle I/O class on each of
// its threads.
func prioritizeIdle() {
	os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)
	tasks, _ := os.ReadDir("/proc/self/task")
	const ioprio = 3 << 13 // IOPRIO_CLASS_IDLE
	for _, t := range tasks {
		tid, err := strconv.Atoi(t.Name())
		if err != nil {
			continue
		}
		unix.Setpriority(unix.PRIO_PROCESS, tid, 19)
		unix.Syscall(unix.SYS_IOPRIO_SET, 1, uintptr(tid), ioprio) // IOPRIO_WHO_PROCESS
	}
}
