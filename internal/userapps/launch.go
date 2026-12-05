package userapps

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
)

// In an app's root (docs/CONTRACTS.md "Apps", Places).
const (
	StartRel      = ".vaporos/start"      // the shortcut's target, zero bytes: the hook always replaces it
	InstallingRel = ".vaporos/installing" // touched at each install run
	runBatRel     = ".vaporos/run.bat"
	regRel        = ".vaporos/vaporos.reg"
	filesDir      = "files"
	driveDRel     = "pfx/dosdevices/d:" // the install run's second name for C:
	driveDTarget  = "../drive_c"
)

const (
	cmdExe     = `C:\windows\system32\cmd.exe`
	msiexecExe = `C:\windows\system32\msiexec.exe`
	protonVerb = "waitforexitandrun"
)

// runBat runs the installer it is given and waits for it. It is fixed
// text: nothing of the person's goes into it. The tray is hidden first,
// so a setup that closes to the tray quits; exit 0, so Steam never shows
// an installer's own exit code as an error.
const runBat = "@echo off\r\n" +
	`reg import "%~dp0vaporos.reg"` + "\r\n" +
	`start "" /wait %*` + "\r\n" +
	"exit /b 0\r\n"

// regText hides the Windows tray, which nobody can reach under gamescope.
// It is Star Citizen's.
const regText = "REGEDIT4\r\n\r\n" +
	`[HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Policies\Explorer]` + "\r\n" +
	`"NoTrayItemsDisplay"=dword:00000001` + "\r\n"

// LaunchHook turns the start of an app's tile, whose target is the root's
// zero-byte .vaporos/start under Steam's default Proton, into what the app
// starts now: in phase install its installer, through run.bat, and in
// phase play its program. It runs as vapor in `vos ext launch`, and reads
// apps.json for everything: the command names only the key. Steam's line,
// after the dispatcher's own words, is
//
//	…/_v2-entry-point --verb=waitforexitandrun -- …/proton waitforexitandrun <root>/.vaporos/start
func (helper) LaunchHook(ctx context.Context, l *extensions.Launch) error {
	key, ok := strings.CutPrefix(l.Shortcut, Owner+"/")
	if !ok {
		return nil
	}
	r, err := Load(config.AppsFile())
	if err != nil {
		return fmt.Errorf("apps.json: %w", err)
	}
	a := r.ByKey(key)
	if a == nil || r.IsRetired(key) {
		return refusal(CodeAppRemoved, "no app has the key %q", key)
	}
	switch a.State {
	case StateReceiving:
		return refusal(CodeNotReady, "%s is still receiving its files", a.ID)
	case StateUnpacking:
		return refusal(CodeUnpacking, "%s is being unpacked", a.ID)
	case StateFailed:
		return refusal(CodeAppFailed, "%s failed to unpack (%s)", a.ID, a.Error)
	}
	if err := reach(a); err != nil {
		return err
	}
	root := a.Root()
	at, err := startArg(l.Argv, root)
	if err != nil {
		return err
	}

	var with []string
	if a.Phase == PhaseInstall {
		if err := scannedSince(a, root); err != nil {
			return err
		}
		if with, l.Dir, err = installRun(a, root); err != nil {
			return err
		}
		if a.Split() {
			// pressure-vessel's container shares the drives VaporOS mounts
			// below /var/mnt only through this.
			l.Env = addMount(l.Env, path.Join(a.FilesRoot(), filesDir))
		}
		// Proton's log of the run, to tell over ssh why a setup failed.
		l.Env = setEnv(l.Env, "PROTON_LOG", "1")
		l.Env = setEnv(l.Env, "PROTON_LOG_DIR", path.Join(root, ".vaporos"))
	} else if with, l.Dir, err = playRun(a, root); err != nil {
		return err
	}
	l.Env = setEnv(l.Env, "STEAM_COMPAT_DATA_PATH", root)
	// Mid-resize, gamescope's WSI layer would move a Vulkan program's new
	// swapchain to the Xwayland fallback and refuse its format, as it does
	// Star Citizen's.
	l.Env = setEnv(l.Env, "GAMESCOPE_WSI_FORCE_BYPASS", "1")
	l.Argv = slices.Concat(l.Argv[:at], with, l.Argv[at+1:])
	if a.Phase == PhaseInstall {
		// Last: its pid is this process's, which the run's command
		// replaces once the dispatcher execs it.
		if err := startClsFix(root); err != nil {
			log.Printf("apps: %s: starting vos apps cls-fix: %v", a.ID, err)
		}
	}
	return nil
}

// hookFree is the free space the hook goes by (a seam for tests).
var hookFree = gamedrive.Free

// reach is the place's judgement of a's root (Places), as a refusal the
// person can act on.
func reach(a *App) error {
	ms, err := gamedrive.ReadMounts()
	if err != nil {
		return err
	}
	if _, err := Locate(ms, a); err != nil {
		switch code := gamedrive.CodeOf(err); code {
		case CodeNotConnected, CodeFilesMissing:
			return extensions.Refuse(code, err)
		}
		return err
	}
	return nil
}

// reachFiles is the place's judgement of a split app's files root, as
// the installer's refusals.
func reachFiles(a *App) error {
	ms, err := gamedrive.ReadMounts()
	if err != nil {
		return err
	}
	if _, err := LocateFiles(ms, a); err != nil {
		switch gamedrive.CodeOf(err) {
		case CodeNotConnected:
			return extensions.Refuse(CodeInstallerNotConnected, err)
		case CodeFilesMissing:
			return extensions.Refuse(CodeInstallerMissing, err)
		}
		return err
	}
	return nil
}

// scannedSince refuses setting-up while the last install run has not been
// scanned: its .vaporos/installing is newer than scanned_at, the watch's
// own condition. A start then would run the installer again instead of
// what it installed.
func scannedSince(a *App, root string) error {
	mt, err := modTime(root, InstallingRel)
	if err != nil {
		return nil // no run yet, or no marker to go by
	}
	var scanned time.Time
	if a.ScannedAt != "" {
		scanned, _ = time.Parse(time.RFC3339, a.ScannedAt)
	}
	if mt.Truncate(time.Second).After(scanned) {
		return refusal(CodeSettingUp, "%s's last install run has not been scanned yet", a.ID)
	}
	return nil
}

// startArg is the index of the argument the hook replaces: the one
// <root>/.vaporos/start after Proton's verb, else the last. A command
// without Steam's compatibility tool, or with nothing after its verb, is
// no-proton: the tile was changed to run some other way.
func startArg(argv []string, root string) (int, error) {
	verb := -1
	for i := len(argv) - 2; i >= 0; i-- {
		if path.Base(argv[i]) == "proton" && argv[i+1] == protonVerb {
			verb = i + 1
			break
		}
	}
	if verb < 0 || verb == len(argv)-1 {
		return 0, refusal(CodeNoProton, "the command runs no proton %s with a program", protonVerb)
	}
	start := path.Join(root, StartRel)
	for i := verb + 1; i < len(argv); i++ {
		if argv[i] == start {
			return i, nil
		}
	}
	return len(argv) - 1, nil
}

// installRun is the install run: cmd running run.bat with the installer,
// msiexec in front of an .msi, in the installer's folder (in the files
// root, which may be on another drive). It writes the batch and registry
// files and touches the marker vosd's end-of-install watch goes by.
func installRun(a *App, root string) ([]string, string, error) {
	if a.Installer == "" {
		return nil, "", fmt.Errorf("%s is in phase install without an installer", a.ID)
	}
	if a.Split() {
		if err := reachFiles(a); err != nil {
			return nil, "", err
		}
	}
	// A setup added later (Adding a setup) is no part of the check, and
	// installs about what its own files take.
	files := a.Files
	if top := AddedFolder(a.Installer); top != "" && containsPath(a.Added, a.Installer) {
		files = nil
		for _, f := range a.Added {
			if AddedFolder(f.Path) == top {
				files = append(files, f)
			}
		}
	} else {
		switch a.Checked {
		case CheckedDamaged:
			return nil, "", refusal(CodeDamaged, "%s's files do not match their checksums: %s", a.ID, strings.Join(a.Damaged, ", "))
		case CheckedNone:
			return nil, "", refusal(CodeVerifying, "%s's files have not been checked yet", a.ID)
		}
	}
	p, err := a.Place()
	if err != nil {
		return nil, "", err
	}
	var need int64
	for _, f := range files {
		need += f.Size
	}
	if free, err := hookFree(root); err == nil && int64(min(free, 1<<62)) < Reserve(p.System)+need {
		return nil, "", refusal(CodeNoSpace, "%d bytes free on %s, less than %d kept free and the %d the setup's files take", free, p.Name, Reserve(p.System), need)
	}
	froot := a.FilesRoot()
	if !gamedrive.SafePath(froot) {
		return nil, "", fmt.Errorf("the files root %q holds characters cmd would misread", froot)
	}
	if err := CheckInstallerPath(a.Installer); err != nil {
		return nil, "", err
	}
	rel := path.Join(filesDir, a.Installer)
	if err := regularFile(froot, rel); err != nil {
		return nil, "", extensions.Refuse(CodeInstallerMissing, err)
	}
	for _, f := range []struct{ rel, text string }{{regRel, regText}, {runBatRel, runBat}} {
		if err := writeIfChanged(root, f.rel, f.text); err != nil {
			return nil, "", extensions.Refuse(CodeCantWrite, err)
		}
	}
	if err := gamerfs.WriteFile(root, InstallingRel, nil, 0o644, -1, -1, gamerfs.DirPerm(0o755)); err != nil {
		return nil, "", extensions.Refuse(CodeCantWrite, err)
	}
	if err := nameDriveD(root); err != nil {
		log.Printf("apps: %s: naming its drive C: as D: too: %v", a.ID, err)
	}
	with := []string{cmdExe, "/c", dosPath(path.Join(root, runBatRel))}
	if IsMSI(a.Installer) {
		with = append(with, msiexecExe, "/i")
	}
	with = append(with, dosPath(path.Join(froot, rel)))
	// A ready-made setup installs without asking.
	with = append(with, readyArgs(a)...)
	return with, filepath.Dir(filepath.Join(froot, rel)), nil
}

// nameDriveD gives the prefix a D: that is its C:, unless it has a D:
// already. A setup that picks the first disk that is not the system's
// (FitGirl's: `<drive>:\Games\<name>`) finds only Z: otherwise, which is /
// in Proton's container, held in memory and gone with the run; with D:
// its default folder is on the app's own drive. Proton makes the prefix
// around a dosdevices folder that is there already.
func nameDriveD(root string) error {
	dir := path.Dir(driveDRel)
	if err := gamerfs.MkdirAll(root, dir, 0o755, -1, -1); err != nil {
		return err
	}
	dfd, err := openDirBeneath(root, dir)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	err = unix.Symlinkat(driveDTarget, dfd, path.Base(driveDRel))
	if errors.Is(err, unix.EEXIST) {
		return nil
	}
	return err
}

// openDirBeneath opens the folder rel beneath root, following no symlink
// in rel.
func openDirBeneath(root, rel string) (int, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: root, Err: err}
	}
	for _, name := range strings.Split(rel, "/") {
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return -1, &os.PathError{Op: "open", Path: path.Join(root, rel), Err: err}
		}
		fd = next
	}
	return fd, nil
}

// driveDIsC reports whether the prefix beneath rootfd has the D: that
// nameDriveD makes.
func driveDIsC(rootfd int) bool {
	buf := make([]byte, len(driveDTarget)+1)
	n, err := unix.Readlinkat(rootfd, driveDRel, buf)
	return err == nil && string(buf[:n]) == driveDTarget
}

// playRun is the program the app starts, as a Unix path (Proton takes
// one), with its arguments, in its working folder.
func playRun(a *App, root string) ([]string, string, error) {
	if a.Target == "" {
		return nil, "", refusal(CodeChooseProgram, "%s has no program chosen", a.ID)
	}
	if err := regularFile(root, a.Target); err != nil {
		return nil, "", extensions.Refuse(CodeProgramMissing, err)
	}
	exe := filepath.Join(root, a.Target)
	dir := filepath.Dir(exe)
	if a.Workdir != "" {
		if fi, err := os.Stat(filepath.Join(root, a.Workdir)); err == nil && fi.IsDir() {
			dir = filepath.Join(root, a.Workdir)
		} else {
			log.Printf("apps: %s: its working folder %q is no folder; starting in the program's", a.ID, a.Workdir)
		}
	}
	return append([]string{exe}, a.Args...), dir, nil
}

// regularFile checks that rel beneath root is a regular file reached
// without a symlink.
func regularFile(root, rel string) error {
	f, err := gamerfs.Open(root, rel)
	if err != nil {
		return err
	}
	return f.Close()
}

// writeIfChanged replaces rel beneath root with text unless it holds text
// already, so a start that changes nothing leaves the file alone.
func writeIfChanged(root, rel, text string) error {
	if b, err := gamerfs.ReadFile(root, rel, int64(len(text))); err == nil && string(b) == text {
		return nil
	}
	return gamerfs.WriteFile(root, rel, []byte(text), 0o644, -1, -1, gamerfs.DirPerm(0o755))
}

// dosPath is p as Wine sees it: Proton maps Z: to /.
func dosPath(p string) string { return "Z:" + strings.ReplaceAll(p, "/", `\`) }

// addMount adds dir to STEAM_COMPAT_MOUNTS in env, a colon list whose
// other paths stay.
func addMount(env []string, dir string) []string {
	var list []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "STEAM_COMPAT_MOUNTS="); ok {
			for _, x := range strings.Split(v, ":") {
				if x != "" && !slices.Contains(list, x) {
					list = append(list, x)
				}
			}
			break
		}
	}
	if !slices.Contains(list, dir) {
		list = append(list, dir)
	}
	return setEnv(env, "STEAM_COMPAT_MOUNTS", strings.Join(list, ":"))
}

// setEnv sets key in env, replacing every value it had.
func setEnv(env []string, key, val string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, key+"=") })
	return append(env, key+"="+val)
}
