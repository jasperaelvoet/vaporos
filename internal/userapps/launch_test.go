package userapps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

const hookSteamHome = "/var/home/vapor/.local/share/Steam"

// hookLine is what Steam runs for an app's tile, after the dispatcher's
// own words (`vos ext launch --shortcut apps/<key>`): the command Steam's
// default compatibility tool on a Steam Linux Runtime gets, with the
// reaper line in front when Steam puts it there.
func hookLine(exe string, reaper bool) []string {
	var argv []string
	if reaper {
		argv = []string{hookSteamHome + "/ubuntu12_32/reaper", "SteamLaunch", "AppId=2988302405", "--",
			hookSteamHome + "/ubuntu12_32/steam-launch-wrapper", "--"}
	}
	return append(argv,
		hookSteamHome+"/steamapps/common/SteamLinuxRuntime_sniper/_v2-entry-point", "--verb=waitforexitandrun", "--",
		"/usr/share/steam/compatibilitytools.d/proton-cachyos-slr/proton", "waitforexitandrun", exe)
}

var hookEnv = []string{
	"HOME=/var/home/vapor",
	"STEAM_COMPAT_DATA_PATH=" + hookSteamHome + "/steamapps/compatdata/2988302405",
	"STEAM_COMPAT_CLIENT_INSTALL_PATH=" + hookSteamHome,
	"SteamGameId=12834715286934503424",
	"LD_PRELOAD=" + hookSteamHome + "/ubuntu12_32/gameoverlayrenderer.so",
}

func hookEnvOf(env []string, key string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

// The apps the hook tests start: an installer on the system drive, an
// .msi on the game drive, a portable folder and an installed game.
const (
	setupID    = "ab2cd3ef4gh"
	msiID      = "ac2cd3ef4gh"
	folderID   = "ad2cd3ef4gh"
	heroesID   = "ae2cd3ef4gh"
	retiredKey = setupID + "-1"
)

// hookBox is a PC for the hook: the system drive at root (vapor's home and
// /var/lib/vos on it), the game drive SATA1TB, apps.json and each app's
// root as vosd leaves it.
type hookBox struct {
	t      *testing.T
	root   string
	rec    *Record
	clsFix []string // the roots the hook started vos apps cls-fix for
}

func newHookBox(t *testing.T) *hookBox {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	hookMust(t, err)
	mi, by, mnt, home, state := gamedrive.MountInfoPath, gamedrive.ByUUIDDir, gamedrive.MntBase, config.GamerHome, config.StateDir
	t.Cleanup(func() {
		gamedrive.MountInfoPath, gamedrive.ByUUIDDir, gamedrive.MntBase, config.GamerHome, config.StateDir = mi, by, mnt, home, state
	})
	gamedrive.MountInfoPath = filepath.Join(root, "mountinfo")
	gamedrive.ByUUIDDir = filepath.Join(root, "dev/disk/by-uuid")
	gamedrive.MntBase = filepath.Join(root, "var/mnt")
	config.GamerHome = filepath.Join(root, "var/home/vapor")
	config.StateDir = filepath.Join(root, "var/lib/vos")
	for _, d := range []string{gamedrive.ByUUIDDir, config.GamerHome, config.StateDir, filepath.Join(gamedrive.MntBase, "SATA1TB")} {
		hookMust(t, os.MkdirAll(d, 0o755))
	}
	hookWrite(t, filepath.Join(root, "dev/nvme0n1p4"), "")
	hookWrite(t, filepath.Join(root, "dev/sdb1"), "")
	hookMust(t, os.Symlink("../../sdb1", filepath.Join(gamedrive.ByUUIDDir, testUUID)))
	b := &hookBox{t: t, root: root}
	b.mount(true)
	free := hookFree
	t.Cleanup(func() { hookFree = free })
	hookFree = func(string) (uint64, error) { return 1 << 40, nil }
	start := startClsFix
	t.Cleanup(func() { startClsFix = start })
	startClsFix = func(root string) error {
		b.clsFix = append(b.clsFix, root)
		return nil
	}

	created := "2026-12-03T10:00:00Z"
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	b.rec = &Record{Schema: Schema, Retired: []string{ShortcutRef(retiredKey)}, Apps: []*App{
		{ID: setupID, Key: setupID, Name: "Heroes", Kind: KindWindows, Source: SourceInstaller, Disk: "/var", FilesDisk: "/var",
			Files:     []File{{"setup (1).exe", 2}, {"setup (1)-1.bin", 2}},
			Installer: "setup (1).exe", Installers: []string{"setup (1).exe"}, State: StateReady, Phase: PhaseInstall, Checked: CheckedUnchecked, Created: created},
		{ID: msiID, Key: msiID + "-2", Name: "Office Thing", Kind: KindWindows, Source: SourceInstaller,
			Disk: game, UUID: testUUID, FilesDisk: game, FilesUUID: testUUID,
			Files: []File{{"Tools/Setup.MSI", 2}}, Installer: "Tools/Setup.MSI", Installers: []string{"Tools/Setup.MSI"}, State: StateReady, Phase: PhaseInstall, Checked: CheckedUnchecked, Created: created},
		{ID: folderID, Key: folderID, Name: "Portable Game", Kind: KindWindows, Source: SourceFolder,
			Disk: game, UUID: testUUID, FilesDisk: game, FilesUUID: testUUID, Files: []File{{"Game/game.exe", 2}, {"Game/data.pak", 2}},
			State: StateReady, Phase: PhasePlay, Target: "files/Game/game.exe", Workdir: "files/Game",
			Args: []string{"-windowed", "--lang=en"}, Created: created},
		{ID: heroesID, Key: heroesID, Name: "HoMM 3", Kind: KindWindows, Source: SourceInstaller, Disk: "/var", FilesDisk: "/var",
			Files: []File{{"setup.exe", 2}}, Installer: "setup.exe", Installers: []string{"setup.exe"}, State: StateReady, Phase: PhasePlay,
			Target: "pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe", Created: created},
	}}
	b.save()
	for _, a := range b.rec.Apps {
		root := a.Root()
		hookWrite(t, filepath.Join(root, StartRel), "")
		for _, f := range a.Files {
			hookWrite(t, filepath.Join(root, "files", f.Path), "MZ")
		}
		if p, _ := a.Place(); !p.System {
			hookWrite(t, filepath.Join(root, gamedrive.Marker), testUUID+"\n")
		}
	}
	hookWrite(t, filepath.Join(b.app(heroesID).Root(), "pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe"), "MZ")
	return b
}

func (b *hookBox) mount(game bool) {
	lines := []string{
		"22 1 259:2 / / ro,relatime shared:1 - erofs /dev/nvme0n1p2 ro,user_xattr",
		fmt.Sprintf("23 22 259:4 /var %s rw,relatime shared:2 - ext4 %s/dev/nvme0n1p4 rw", b.root, b.root),
	}
	if game {
		lines = append(lines, fmt.Sprintf("40 23 8:17 / %s rw,noatime shared:20 - ext4 %s/dev/sdb1 rw",
			filepath.Join(gamedrive.MntBase, "SATA1TB"), b.root))
	}
	hookWrite(b.t, gamedrive.MountInfoPath, strings.Join(lines, "\n")+"\n")
}

func (b *hookBox) save() { hookMust(b.t, Save(config.AppsFile(), b.rec)) }

func (b *hookBox) app(id string) *App {
	a := b.rec.Find(id)
	if a == nil {
		b.t.Fatalf("no app %s", id)
	}
	return a
}

// start runs the hook for the tile of key, as Steam starts it.
func (b *hookBox) start(key string, reaper bool) (*extensions.Launch, error) {
	exe := "/nowhere/.vaporos/start"
	if a := b.rec.ByKey(key); a != nil {
		exe = filepath.Join(a.Root(), StartRel)
	}
	l := &extensions.Launch{Shortcut: "apps/" + key, Argv: hookLine(exe, reaper), Env: slices.Clone(hookEnv)}
	return l, (helper{}).LaunchHook(context.Background(), l)
}

func hookDos(p string) string { return "Z:" + strings.ReplaceAll(p, "/", `\`) }

// The batch file the install run starts, word for word (docs/CONTRACTS.md
// "Apps", Launch hook).
const goldenRunBat = "@echo off\r\n" +
	"reg import \"%~dp0vaporos.reg\"\r\n" +
	"start \"\" /wait %*\r\n" +
	"exit /b 0\r\n"

const goldenReg = "REGEDIT4\r\n\r\n" +
	"[HKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Policies\\Explorer]\r\n" +
	"\"NoTrayItemsDisplay\"=dword:00000001\r\n"

func TestLaunchInstall(t *testing.T) {
	for _, reaper := range []bool{false, true} {
		b := newHookBox(t)
		root := b.app(setupID).Root()
		l, err := b.start(setupID, reaper)
		if err != nil {
			t.Fatal(err)
		}
		before := hookLine(filepath.Join(root, StartRel), reaper)
		want := append(before[:len(before)-1:len(before)-1],
			`C:\windows\system32\cmd.exe`, "/c", hookDos(root)+`\.vaporos\run.bat`, hookDos(root)+`\files\setup (1).exe`)
		if !slices.Equal(l.Argv, want) {
			t.Errorf("reaper %v: argv\n%q\nwant\n%q", reaper, l.Argv, want)
		}
		if l.Dir != root+"/files" {
			t.Errorf("dir %q", l.Dir)
		}
		if got := hookEnvOf(l.Env, "STEAM_COMPAT_DATA_PATH"); !slices.Equal(got, []string{root}) {
			t.Errorf("STEAM_COMPAT_DATA_PATH %q", got)
		}
		if got := hookEnvOf(l.Env, "GAMESCOPE_WSI_FORCE_BYPASS"); !slices.Equal(got, []string{"1"}) {
			t.Errorf("GAMESCOPE_WSI_FORCE_BYPASS %q", got)
		}
		if got := hookEnvOf(l.Env, "LD_PRELOAD"); len(got) != 1 {
			t.Error("the program lost Steam's environment")
		}
		if got := hookRead(t, filepath.Join(root, ".vaporos/run.bat")); got != goldenRunBat {
			t.Errorf("run.bat %q", got)
		}
		if got := hookRead(t, filepath.Join(root, ".vaporos/vaporos.reg")); got != goldenReg {
			t.Errorf("vaporos.reg %q", got)
		}
		if _, err := os.Stat(filepath.Join(root, InstallingRel)); err != nil {
			t.Errorf("installing: %v", err)
		}
		if got, err := os.Readlink(filepath.Join(root, "pfx/dosdevices/d:")); err != nil || got != "../drive_c" {
			t.Errorf("d: is %q, %v", got, err)
		}
	}
}

// A prefix's own D: stays, and so does a dosdevices that is no folder:
// the install run goes on without the second name.
func TestLaunchInstallDriveD(t *testing.T) {
	b := newHookBox(t)
	root := b.app(setupID).Root()
	dos := filepath.Join(root, "pfx/dosdevices")
	hookMust(t, os.MkdirAll(dos, 0o755))
	hookMust(t, os.Symlink("/mnt/other", filepath.Join(dos, "d:")))
	_, err := b.start(setupID, true)
	hookMust(t, err)
	if got, _ := os.Readlink(filepath.Join(dos, "d:")); got != "/mnt/other" {
		t.Errorf("the prefix's own d: became %q", got)
	}

	b = newHookBox(t)
	root = b.app(setupID).Root()
	outside := t.TempDir()
	hookMust(t, os.MkdirAll(filepath.Join(root, "pfx"), 0o755))
	hookMust(t, os.Symlink(outside, filepath.Join(root, "pfx/dosdevices")))
	if _, err := b.start(setupID, true); err != nil {
		t.Fatalf("the run stopped over d:: %v", err)
	}
	if names, _ := os.ReadDir(outside); len(names) != 0 {
		t.Errorf("wrote through a symlink: %v", names)
	}
}

// Each install run touches the marker; the batch and registry files are
// replaced only when they differ.
func TestLaunchInstallAgain(t *testing.T) {
	b := newHookBox(t)
	root := b.app(setupID).Root()
	_, err := b.start(setupID, true)
	hookMust(t, err)
	bat, _ := os.Stat(filepath.Join(root, ".vaporos/run.bat"))
	old := time.Now().Add(-time.Hour)
	hookMust(t, os.Chtimes(filepath.Join(root, InstallingRel), old, old))
	b.app(setupID).ScannedAt = Timestamp(old.Add(time.Minute)) // that run was scanned
	b.save()
	hookWrite(t, filepath.Join(root, ".vaporos/vaporos.reg"), "stale")

	_, err = b.start(setupID, true)
	hookMust(t, err)
	if again, _ := os.Stat(filepath.Join(root, ".vaporos/run.bat")); !os.SameFile(bat, again) {
		t.Error("an unchanged run.bat was written again")
	}
	if got := hookRead(t, filepath.Join(root, ".vaporos/vaporos.reg")); got != goldenReg {
		t.Errorf("vaporos.reg %q", got)
	}
	if fi, err := os.Stat(filepath.Join(root, InstallingRel)); err != nil || !fi.ModTime().After(old.Add(time.Minute)) {
		t.Errorf("installing was not touched: %v", err)
	}
}

// A start between an install run's end and its scan is refused: the
// installer would run again instead of what it installed.
func TestLaunchInstallNotScannedYet(t *testing.T) {
	b := newHookBox(t)
	root := b.app(setupID).Root()
	_, err := b.start(setupID, true)
	hookMust(t, err)
	_, err = b.start(setupID, true)
	if code := refusalOf(err); code != CodeSettingUp {
		t.Fatalf("a start before the scan: %v", err)
	}
	marker := filepath.Join(root, InstallingRel)
	old := time.Now().Add(-time.Hour)
	hookMust(t, os.Chtimes(marker, old, old))
	b.app(setupID).ScannedAt = Timestamp(old.Add(time.Second))
	b.save()
	if _, err := b.start(setupID, true); err != nil {
		t.Fatalf("a start after the scan: %v", err)
	}
}

func TestLaunchInstallMSI(t *testing.T) {
	b := newHookBox(t)
	a := b.app(msiID)
	root := a.Root()
	if !strings.HasPrefix(root, filepath.Join(gamedrive.MntBase, "SATA1TB/VaporOS/apps/")) {
		t.Fatalf("root %s", root)
	}
	l, err := b.start(a.Key, false)
	hookMust(t, err)
	before := hookLine(filepath.Join(root, StartRel), false)
	want := append(before[:len(before)-1:len(before)-1],
		`C:\windows\system32\cmd.exe`, "/c", hookDos(root)+`\.vaporos\run.bat`,
		`C:\windows\system32\msiexec.exe`, "/i", hookDos(root)+`\files\Tools\Setup.MSI`)
	if !slices.Equal(l.Argv, want) {
		t.Errorf("argv\n%q\nwant\n%q", l.Argv, want)
	}
	if l.Dir != root+"/files/Tools" {
		t.Errorf("dir %q", l.Dir)
	}
}

func TestLaunchPlay(t *testing.T) {
	b := newHookBox(t)
	root := b.app(folderID).Root()
	start := filepath.Join(root, StartRel)
	// The start file is replaced where it is, and what follows it stays.
	l := &extensions.Launch{Shortcut: "apps/" + folderID, Argv: append(hookLine(start, true), "-extra"), Env: slices.Clone(hookEnv)}
	hookMust(t, (helper{}).LaunchHook(context.Background(), l))
	before := hookLine(start, true)
	want := append(before[:len(before)-1:len(before)-1], root+"/files/Game/game.exe", "-windowed", "--lang=en", "-extra")
	if !slices.Equal(l.Argv, want) {
		t.Errorf("argv\n%q\nwant\n%q", l.Argv, want)
	}
	if l.Dir != root+"/files/Game" {
		t.Errorf("dir %q", l.Dir)
	}
	if got := hookEnvOf(l.Env, "STEAM_COMPAT_DATA_PATH"); !slices.Equal(got, []string{root}) {
		t.Errorf("STEAM_COMPAT_DATA_PATH %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".vaporos/run.bat")); err == nil {
		t.Error("a play run wrote run.bat")
	}

	// Without a workdir, or with one that is gone, the program's folder.
	heroes := b.app(heroesID).Root()
	for _, workdir := range []string{"", "pfx/drive_c/gone"} {
		b.app(heroesID).Workdir = workdir
		b.save()
		l, err := b.start(heroesID, false)
		hookMust(t, err)
		exe := heroes + "/pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe"
		if l.Argv[len(l.Argv)-1] != exe || l.Dir != filepath.Dir(exe) {
			t.Errorf("workdir %q: argv %q, dir %q", workdir, l.Argv, l.Dir)
		}
	}
}

func TestLaunchNotOurs(t *testing.T) {
	newHookBox(t)
	l := &extensions.Launch{Shortcut: "star-citizen/launcher", Argv: hookLine("/x/RSI.exe", false), Env: slices.Clone(hookEnv)}
	hookMust(t, (helper{}).LaunchHook(context.Background(), l))
	if !slices.Equal(l.Argv, hookLine("/x/RSI.exe", false)) || !slices.Equal(l.Env, hookEnv) || l.Dir != "" {
		t.Errorf("another owner's launch changed: %+v", l)
	}
}

func refusalOf(err error) string {
	var r *extensions.Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestLaunchRefusals(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		setup func(b *hookBox)
		argv  func(b *hookBox, argv []string) []string
		code  string
	}{
		{name: "unknown key", key: "ax2cd3ef4gh", code: CodeAppRemoved},
		{name: "retired key", key: retiredKey, code: CodeAppRemoved},
		{name: "receiving", key: setupID, code: CodeNotReady, setup: func(b *hookBox) {
			b.app(setupID).State = StateReceiving
			b.save()
		}},
		{name: "unpacking", key: folderID, code: CodeUnpacking, setup: func(b *hookBox) {
			b.zipApp(StateUnpacking)
		}},
		{name: "failed", key: folderID, code: CodeAppFailed, setup: func(b *hookBox) {
			b.zipApp(StateFailed)
		}},
		{name: "drive gone", key: msiID + "-2", code: CodeNotConnected, setup: func(b *hookBox) { b.mount(false) }},
		{name: "other marker", key: folderID, code: CodeFilesMissing, setup: func(b *hookBox) {
			hookWrite(b.t, filepath.Join(b.app(folderID).Root(), gamedrive.Marker), "0f1e2d3c-4b5a-4697-8877-665544332211\n")
		}},
		{name: "system root gone", key: setupID, code: CodeFilesMissing, setup: func(b *hookBox) {
			root := b.app(setupID).Root()
			hookMust(b.t, os.Rename(root, root+".moved"))
		}},
		{name: "installer gone", key: setupID, code: CodeInstallerMissing, setup: func(b *hookBox) {
			hookMust(b.t, os.Remove(filepath.Join(b.app(setupID).Root(), "files/setup (1).exe")))
		}},
		{name: "installer a symlink", key: setupID, code: CodeInstallerMissing, setup: func(b *hookBox) {
			p := filepath.Join(b.app(setupID).Root(), "files/setup (1).exe")
			hookMust(b.t, os.Rename(p, p+".real"))
			hookMust(b.t, os.Symlink(filepath.Base(p)+".real", p))
		}},
		{name: "no proton", key: setupID, code: CodeNoProton, argv: func(b *hookBox, _ []string) []string {
			return []string{filepath.Join(b.app(setupID).Root(), StartRel)}
		}},
		{name: "another verb", key: folderID, code: CodeNoProton, argv: func(_ *hookBox, argv []string) []string {
			argv[len(argv)-2] = "run"
			return argv
		}},
		{name: "nothing after the verb", key: folderID, code: CodeNoProton, argv: func(_ *hookBox, argv []string) []string {
			return argv[:len(argv)-1]
		}},
		{name: "no program", key: folderID, code: CodeChooseProgram, setup: func(b *hookBox) {
			b.app(folderID).Target, b.app(folderID).Workdir = "", ""
			b.save()
		}},
		{name: "program gone", key: heroesID, code: CodeProgramMissing, setup: func(b *hookBox) {
			hookMust(b.t, os.Remove(filepath.Join(b.app(heroesID).Root(), b.app(heroesID).Target)))
		}},
		{name: "program through a symlink", key: heroesID, code: CodeProgramMissing, setup: func(b *hookBox) {
			dir := filepath.Join(b.app(heroesID).Root(), "pfx/drive_c/GOG Games")
			hookMust(b.t, os.Rename(dir, dir+" real"))
			hookMust(b.t, os.Symlink(filepath.Base(dir)+" real", dir))
		}},
		{name: "unreadable apps.json", key: setupID, code: "", setup: func(b *hookBox) {
			hookWrite(b.t, config.AppsFile(), `{"schema":1,"apps":[],"armed":null}`)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newHookBox(t)
			var start string
			if a := b.rec.ByKey(c.key); a != nil {
				start = filepath.Join(a.Root(), StartRel)
			}
			if c.setup != nil {
				c.setup(b)
			}
			argv := hookLine(start, true)
			if c.argv != nil {
				argv = c.argv(b, argv)
			}
			l := &extensions.Launch{Shortcut: "apps/" + c.key, Argv: slices.Clone(argv), Env: slices.Clone(hookEnv)}
			err := (helper{}).LaunchHook(context.Background(), l)
			if err == nil || refusalOf(err) != c.code {
				t.Fatalf("code %q (%v), want %q", refusalOf(err), err, c.code)
			}
			if c.code != "" {
				if _, ok := (helper{}).MessageText(c.code); !ok {
					t.Errorf("%s has no words, so the dispatcher would record hook-failed", c.code)
				}
			}
			if !slices.Equal(l.Argv, argv) || !slices.Equal(l.Env, hookEnv) || l.Dir != "" {
				t.Errorf("a refused launch changed: %+v", l)
			}
			if a := b.rec.ByKey(c.key); a != nil {
				if _, err := os.Stat(filepath.Join(a.Root(), InstallingRel)); err == nil {
					t.Error("a refused launch touched installing")
				}
			}
		})
	}
}

// zipApp turns the portable folder into a zip in state.
func (b *hookBox) zipApp(state string) {
	a := b.app(folderID)
	a.Source, a.Files, a.State, a.Target, a.Workdir, a.Args = SourceArchive, []File{{"game.zip", 2}}, state, "", "", nil
	b.save()
}

func TestLaunchCantWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only folder")
	}
	b := newHookBox(t)
	dir := filepath.Join(b.app(setupID).Root(), ".vaporos")
	hookMust(t, os.Chmod(dir, 0o555))
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	l, err := b.start(setupID, false)
	if refusalOf(err) != CodeCantWrite {
		t.Fatalf("%v", err)
	}
	if l.Dir != "" || l.Argv[len(l.Argv)-1] != filepath.Join(dir, "start") {
		t.Errorf("a refused launch changed: %+v", l)
	}
}

func hookMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func hookWrite(t *testing.T, p, text string) {
	t.Helper()
	hookMust(t, os.MkdirAll(filepath.Dir(p), 0o755))
	hookMust(t, os.WriteFile(p, []byte(text), 0o644))
}

func hookRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	hookMust(t, err)
	return string(b)
}

// split keeps the setup app's installer on SATA1TB, its root on the
// system drive: the files root as vosd makes it.
func (b *hookBox) split() (root, froot string) {
	b.t.Helper()
	a := b.app(setupID)
	game := filepath.Join(gamedrive.MntBase, "SATA1TB")
	a.FilesDisk, a.FilesUUID = game, testUUID
	b.save()
	root, froot = a.Root(), a.FilesRoot()
	hookMust(b.t, os.RemoveAll(filepath.Join(root, "files")))
	for _, f := range a.Files {
		hookWrite(b.t, filepath.Join(froot, "files", f.Path), "MZ")
	}
	hookWrite(b.t, filepath.Join(froot, gamedrive.Marker), testUUID+"\n")
	return root, froot
}

func TestLaunchInstallSplit(t *testing.T) {
	for name, tc := range map[string]struct{ mounts, want string }{
		"none":    {"", "<files>"},
		"others":  {"/srv/a::/srv/b", "/srv/a:/srv/b:<files>"},
		"already": {"<files>:/srv/a", "<files>:/srv/a"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newHookBox(t)
			root, froot := b.split()
			files := froot + "/files"
			exe := filepath.Join(root, StartRel)
			l := &extensions.Launch{Shortcut: "apps/" + setupID, Argv: hookLine(exe, true), Env: slices.Clone(hookEnv)}
			if tc.mounts != "" {
				l.Env = append(l.Env, "STEAM_COMPAT_MOUNTS="+strings.ReplaceAll(tc.mounts, "<files>", files))
			}
			if err := (helper{}).LaunchHook(context.Background(), l); err != nil {
				t.Fatal(err)
			}
			before := hookLine(exe, true)
			want := append(before[:len(before)-1:len(before)-1],
				`C:\windows\system32\cmd.exe`, "/c", hookDos(root)+`\.vaporos\run.bat`, hookDos(froot)+`\files\setup (1).exe`)
			if !slices.Equal(l.Argv, want) {
				t.Errorf("argv\n%q\nwant\n%q", l.Argv, want)
			}
			if l.Dir != files {
				t.Errorf("dir %q", l.Dir)
			}
			if got := hookEnvOf(l.Env, "STEAM_COMPAT_MOUNTS"); !slices.Equal(got, []string{strings.ReplaceAll(tc.want, "<files>", files)}) {
				t.Errorf("STEAM_COMPAT_MOUNTS %q", got)
			}
			if got := hookEnvOf(l.Env, "STEAM_COMPAT_DATA_PATH"); !slices.Equal(got, []string{root}) {
				t.Errorf("STEAM_COMPAT_DATA_PATH %q", got)
			}
			if _, err := os.Stat(filepath.Join(root, InstallingRel)); err != nil {
				t.Errorf("installing: %v", err)
			}
		})
	}
	// One drive: no STEAM_COMPAT_MOUNTS.
	b := newHookBox(t)
	l, err := b.start(setupID, false)
	if err != nil || hookEnvOf(l.Env, "STEAM_COMPAT_MOUNTS") != nil {
		t.Errorf("one drive: %v, %q", err, hookEnvOf(l.Env, "STEAM_COMPAT_MOUNTS"))
	}
}

func TestLaunchInstallSplitRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		code  string
		setup func(b *hookBox, froot string)
	}{
		"installer's drive away": {CodeInstallerNotConnected, func(b *hookBox, _ string) { b.mount(false) }},
		"marker gone": {CodeInstallerMissing, func(b *hookBox, froot string) {
			hookMust(b.t, os.Remove(filepath.Join(froot, gamedrive.Marker)))
		}},
		"installer gone": {CodeInstallerMissing, func(b *hookBox, froot string) {
			hookMust(b.t, os.Remove(filepath.Join(froot, "files/setup (1).exe")))
		}},
		"no room": {CodeNoSpace, func(b *hookBox, _ string) {
			hookFree = func(string) (uint64, error) { return uint64(Reserve(true)) + 3, nil }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newHookBox(t)
			_, froot := b.split()
			tc.setup(b, froot)
			l, err := b.start(setupID, false)
			if refusalOf(err) != tc.code {
				t.Fatalf("%v, want %s", err, tc.code)
			}
			if l.Dir != "" || hookEnvOf(l.Env, "STEAM_COMPAT_MOUNTS") != nil {
				t.Errorf("a refused launch changed: %+v", l)
			}
		})
	}
	// Once installed, the installer's drive may be away.
	b := newHookBox(t)
	b.split()
	a := b.app(setupID)
	a.Phase, a.Target = PhasePlay, "pfx/drive_c/G/g.exe"
	b.save()
	hookWrite(t, filepath.Join(a.Root(), a.Target), "MZ")
	b.mount(false)
	if l, err := b.start(setupID, false); err != nil || hookEnvOf(l.Env, "STEAM_COMPAT_MOUNTS") != nil {
		t.Fatalf("play with the installer's drive away: %v", err)
	}
}

// An install run gets Proton's log in .vaporos and starts the unarc.dll
// watcher for its root; a play run gets neither.
func TestLaunchInstallLogAndClsFix(t *testing.T) {
	b := newHookBox(t)
	root := b.app(setupID).Root()
	l, err := b.start(setupID, true)
	hookMust(t, err)
	if got := hookEnvOf(l.Env, "PROTON_LOG"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("PROTON_LOG %q", got)
	}
	if got := hookEnvOf(l.Env, "PROTON_LOG_DIR"); !slices.Equal(got, []string{root + "/.vaporos"}) {
		t.Errorf("PROTON_LOG_DIR %q", got)
	}
	if !slices.Equal(b.clsFix, []string{root}) {
		t.Errorf("cls-fix started for %q", b.clsFix)
	}

	b.clsFix = nil
	hookWrite(t, filepath.Join(b.app(heroesID).Root(), "pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe"), "MZ")
	l, err = b.start(heroesID, true)
	hookMust(t, err)
	if got := slices.Concat(hookEnvOf(l.Env, "PROTON_LOG"), hookEnvOf(l.Env, "PROTON_LOG_DIR")); len(got) != 0 || len(b.clsFix) != 0 {
		t.Errorf("a play run: PROTON_LOG %q, cls-fix %q", got, b.clsFix)
	}

	// A watcher that cannot start leaves the run as it is.
	startClsFix = func(string) error { return errors.New("no fork") }
	hookMust(t, os.Chtimes(filepath.Join(root, InstallingRel), time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)))
	b.app(setupID).ScannedAt = Timestamp(time.Now())
	b.save()
	if _, err := b.start(setupID, true); err != nil {
		t.Fatalf("without the watcher: %v", err)
	}
}

// The check of the files: damaged and not yet checked refuse an install
// run; a play run never looks.
func TestLaunchChecked(t *testing.T) {
	b := newHookBox(t)
	a := b.app(setupID)
	a.Checked, a.Damaged = CheckedDamaged, []string{"fg-01.bin"}
	b.save()
	if _, err := b.start(setupID, true); refusalOf(err) != CodeDamaged {
		t.Fatalf("damaged: %v", err)
	}
	a.Checked, a.Damaged = CheckedNone, []string{}
	b.save()
	if _, err := b.start(setupID, true); refusalOf(err) != CodeVerifying {
		t.Fatalf("not checked: %v", err)
	}
	if len(b.clsFix) != 0 {
		t.Fatalf("a refused run started cls-fix: %q", b.clsFix)
	}
	if _, err := os.Stat(filepath.Join(a.Root(), InstallingRel)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused run touched the marker: %v", err)
	}
	a.Checked = CheckedOK
	b.save()
	if _, err := b.start(setupID, true); err != nil {
		t.Fatalf("checked ok: %v", err)
	}
	h := b.app(heroesID)
	h.Checked, h.Damaged = CheckedDamaged, []string{"setup.exe"}
	b.save()
	hookWrite(t, filepath.Join(h.Root(), "pfx/drive_c/GOG Games/HoMM 3/HEROES3.exe"), "MZ")
	if _, err := b.start(heroesID, true); err != nil {
		t.Fatalf("play with damaged installer files: %v", err)
	}
}
