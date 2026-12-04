//go:build linux

package userapps

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func init() {
	// sandbox-sockets confines itself as the re-exec does and tries the
	// calls a libarchive exploit would leave the sandbox with.
	testProbes["sandbox-sockets"] = func() int {
		runtime.LockOSThread()
		if !sandboxSelf() {
			return sandboxFailed
		}
		if _, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0); err != unix.EPERM {
			return 3
		}
		if _, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0); err != unix.EPERM {
			return 4
		}
		if err := unix.Connect(0, &unix.SockaddrUnix{Name: "/run/user/1000/bus"}); err != unix.EPERM {
			return 5
		}
		if _, err := os.ReadFile("/etc/hostname"); err == nil {
			return 6
		}
		return 0
	}
	// prioritize gives way as unpack does: the OOM killer's first, nice
	// 10, best-effort I/O priority 7.
	testProbes["prioritize"] = func() int {
		prioritize()
		if b, err := os.ReadFile("/proc/self/oom_score_adj"); err != nil || strings.TrimSpace(string(b)) != "1000" {
			return 3
		}
		// getpriority's raw value is 20 - nice.
		if p, err := unix.Getpriority(unix.PRIO_PROCESS, 0); err != nil || 20-p != 10 {
			return 4
		}
		v, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, 1, 0, 0)
		if errno != 0 || v != 2<<13|7 {
			return 5
		}
		return 0
	}
	// prioritizeIdle gives way as a check of the files does: the OOM
	// killer's first, nice 19, the idle I/O class.
	testProbes["prioritize-idle"] = func() int {
		prioritizeIdle()
		if b, err := os.ReadFile("/proc/self/oom_score_adj"); err != nil || strings.TrimSpace(string(b)) != "1000" {
			return 3
		}
		if p, err := unix.Getpriority(unix.PRIO_PROCESS, 0); err != nil || 20-p != 19 {
			return 4
		}
		v, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, 1, 0, 0)
		if errno != 0 || v != 3<<13 {
			return 5
		}
		return 0
	}
}

// The re-exec's sandbox refuses Unix sockets, which Landlock lets
// through, and files outside its rules.
func TestSandboxRefusesSockets(t *testing.T) {
	if landlockABI() == 0 {
		t.Skip("no Landlock")
	}
	p := filepath.Join(t.TempDir(), "archive")
	cliMust(t, os.WriteFile(p, []byte("x"), 0o644))
	f, err := os.Open(p)
	cliMust(t, err)
	defer f.Close()
	runProbe(t, "sandbox-sockets", f)
}

func runProbe(t *testing.T, name string, extra ...*os.File) {
	t.Helper()
	exe, err := os.Executable()
	cliMust(t, err)
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "VOS_TEST_PROBE="+name)
	cmd.ExtraFiles = extra
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the probe %s: %v: %s", name, err, out)
	}
}

func TestPrioritize(t *testing.T) {
	runProbe(t, "prioritize")
}

func TestPrioritizeIdle(t *testing.T) {
	runProbe(t, "prioritize-idle")
}

// The re-exec refuses root (2), extra arguments (2), and runs no bsdtar
// when its sandbox cannot be set up (125), here with a pipe as fd 3,
// which Landlock takes no rule for.
func TestBsdtarReexecRefuses(t *testing.T) {
	exe, err := os.Executable()
	cliMust(t, err)
	want := sandboxFailed
	if os.Geteuid() == 0 {
		want = 2
	}
	r, w, err := os.Pipe()
	cliMust(t, err)
	defer r.Close()
	defer w.Close()
	for args, code := range map[string]int{"apps bsdtar": want, "apps bsdtar --zip": want, "apps bsdtar --zip x": 2, "apps bsdtar --7z": 2} {
		cmd := exec.Command(exe, strings.Fields(args)...)
		cmd.ExtraFiles = []*os.File{r}
		out, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); got != code || len(out) != 0 {
			t.Errorf("%s: exit %d, %q; want %d and nothing written", args, got, out, code)
		}
	}
}

// readPos reads a descriptor's position of the file from /proc, skipping
// fd 3.
func TestReadPos(t *testing.T) {
	p := filepath.Join(t.TempDir(), "archive")
	cliMust(t, os.WriteFile(p, make([]byte, 100), 0o644))
	f, err := os.Open(p)
	cliMust(t, err)
	defer f.Close()
	_, err = f.Seek(42, 0)
	cliMust(t, err)
	var st unix.Stat_t
	cliMust(t, unix.Fstat(int(f.Fd()), &st))
	if pos, ok := readPos(os.Getpid(), uint64(st.Dev), uint64(st.Ino)); !ok || pos != 42 {
		t.Errorf("readPos = %d, %v; want 42", pos, ok)
	}
	if _, ok := readPos(os.Getpid(), uint64(st.Dev), uint64(st.Ino)+1); ok {
		t.Error("readPos found a file nobody opened")
	}
}
