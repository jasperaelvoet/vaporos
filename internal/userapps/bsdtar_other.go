//go:build !linux

package userapps

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

// bsdtarCommand runs bsdtar itself where there is no Landlock (tests on
// other systems): the same command line, descriptors and environment.
func bsdtarCommand(ctx context.Context, archive *os.File, zip bool) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bsdtarPath, bsdtarArgs[1:]...)
	cmd.Args[0] = bsdtarArgs[0]
	cmd.ExtraFiles = []*os.File{archive}
	cmd.Env = bsdtarEnv(zip)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

func sandboxWarning() string { return "" }

func bsdtarMain(bool) int { return 2 }

func readPos(int, uint64, uint64) (int64, bool) { return 0, false }

func prioritize() {}

func prioritizeIdle() {}

func landlockABI() int { return 0 }
