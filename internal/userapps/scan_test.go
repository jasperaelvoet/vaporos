package userapps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	startMenu   = "pfx/drive_c/ProgramData/Microsoft/Windows/Start Menu/Programs"
	userMenu    = "pfx/drive_c/users/steamuser/AppData/Roaming/Microsoft/Windows/Start Menu/Programs"
	userDesktop = "pfx/drive_c/users/steamuser/Desktop"
	homm        = "pfx/drive_c/GOG Games/HoMM 3"
)

func installerApp() *App {
	return &App{ID: "aq3x7kd2mwp", Key: "aq3x7kd2mwp", Name: "HoMM 3", Kind: KindWindows, Source: SourceInstaller,
		Disk: "/var", FilesDisk: "/var", Files: []File{{"setup.exe", 2}, {"setup-1.bin", 2}}, Installer: "setup.exe",
		Installers: []string{"setup.exe"},
		State:      StateReady, Phase: PhaseInstall, Created: "2026-12-03T10:00:00Z"}
}

// prefix lays out what an install run leaves in root, with the run
// begun at t0.
func prefix(t *testing.T, root string, t0 time.Time) {
	t.Helper()
	at := func(rel string, b []byte, mt time.Time) {
		p := filepath.Join(root, rel)
		cliWrite(t, p, b)
		cliMust(t, os.Chtimes(p, mt, mt))
	}
	old, later := t0.Add(-time.Hour), t0.Add(time.Minute)
	at(InstallingRel, nil, t0)
	at("files/setup.exe", []byte("MZ"), old)
	at(homm+"/HEROES3.exe", []byte("MZ"), old) // GOG keeps the build's times
	at(homm+"/h3maped.exe", []byte("MZ"), old)
	at(homm+"/unins000.exe", []byte("MZ"), later)
	at("pfx/drive_c/Program Files/Tool/tool.exe", []byte("MZ"), later)
	at("pfx/drive_c/Program Files (x86)/Common/CrashHandler64.exe", []byte("MZ"), later)
	at("pfx/drive_c/windows/system32/notepad.exe", []byte("MZ"), later)
	cliMust(t, os.Symlink("HEROES3.exe", filepath.Join(root, homm, "link.exe")))
	outside := filepath.Join(filepath.Dir(root), "outside")
	cliWrite(t, filepath.Join(outside, "evil.exe"), []byte("MZ"))
	cliMust(t, os.Symlink(outside, filepath.Join(root, "pfx/drive_c/Program Files/Linked")))

	z := func(rel string) string { return "Z:" + strings.ReplaceAll(filepath.Join(root, rel), "/", `\`) }
	lnk := func(rel string, s lnkSpec, mt time.Time) { at(rel, buildLnk(s), mt) }
	lnk(startMenu+"/HoMM 3/Heroes 3.lnk", lnkSpec{local: `C:\GOG Games\HoMM 3\HEROES3.exe`, localUnicode: true,
		workdir: `C:\GOG Games\HoMM 3`, args: `-windowed "-lang en"`}, later)
	lnk(startMenu+"/HoMM 3/Uninstall Heroes 3.lnk", lnkSpec{local: `C:\GOG Games\HoMM 3\unins000.exe`}, later)
	lnk(userMenu+"/Editor.lnk", lnkSpec{local: `c:\gog games\homm 3\H3MAPED.EXE`}, old)
	lnk(userDesktop+"/Heroes 3.lnk", lnkSpec{local: z(homm + "/HEROES3.exe")}, later)
	lnk(userDesktop+"/Evil.lnk", lnkSpec{local: `Z:\etc\evil.exe`}, later)
	lnk(userDesktop+"/Out.lnk", lnkSpec{local: z("../outside/evil.exe")}, later)
	lnk(userDesktop+"/Link.lnk", lnkSpec{local: `C:\GOG Games\HoMM 3\link.exe`}, later)
	lnk(userDesktop+"/Args.lnk", lnkSpec{local: `C:\GOG Games\HoMM 3\h3maped.exe`, args: `"%PATH%"`}, later)
	lnk(userDesktop+"/Setup.lnk", lnkSpec{local: z("files/setup.exe")}, later)
	lnk(userDesktop+"/D.lnk", lnkSpec{local: `D:\game.exe`}, later)
	lnk(userDesktop+"/Rel.lnk", lnkSpec{rel: `..\..\..\Program Files\Tool\tool.exe`}, later)
	at(userDesktop+"/broken.lnk", []byte("not a link"), later)
}

func scanOut(t *testing.T, b *cliBox, args ...string) ScanResult {
	t.Helper()
	code, out, errs := b.run(append([]string{"scan"}, args...)...)
	if code != 0 {
		t.Fatalf("exit %d, %q, %q", code, out, errs)
	}
	var r ScanResult
	cliMust(t, json.Unmarshal([]byte(out), &r))
	return r
}

func TestScanInstalled(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	t0 := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC)
	prefix(t, root, t0)
	r := scanOut(t, b, "--root", root)

	want := []ScanCandidate{
		{Candidate: Candidate{Target: homm + "/HEROES3.exe", Workdir: homm, Args: []string{"-windowed", "-lang en"},
			Label: "Heroes 3", From: FromStartMenu}, New: true},
		{Candidate: Candidate{Target: homm + "/h3maped.exe", Workdir: homm, Args: []string{}, Label: "Editor", From: FromStartMenu}},
		// The same program without the start menu's arguments is a choice of its own.
		{Candidate: Candidate{Target: homm + "/HEROES3.exe", Workdir: homm, Args: []string{}, Label: "Heroes 3", From: FromDesktop}, New: true},
		{Candidate: Candidate{Target: "pfx/drive_c/Program Files/Tool/tool.exe", Workdir: "pfx/drive_c/Program Files/Tool",
			Args: []string{}, Label: "Rel", From: FromDesktop}, New: true},
	}
	if !reflect.DeepEqual(r.Candidates, want) {
		got, _ := json.MarshalIndent(r.Candidates, "", " ")
		t.Errorf("candidates:\n%s", got)
	}
	if r.Used == nil || *r.Used <= 0 {
		t.Errorf("used: %v", r.Used)
	}
	if c, ok := AutoPick(r.Candidates, true); !ok || c.Target != homm+"/HEROES3.exe" {
		t.Errorf("AutoPick: %+v, %v", c, ok)
	}
}

// A shortcut to D:\ leads into drive C: once the prefix has the install
// run's D:, and nowhere while D: is anything else.
func TestScanDriveD(t *testing.T) {
	for _, target := range []string{"../drive_c", "/mnt/other", ""} {
		b := newCLIBox(t)
		root := b.add(installerApp())
		t0 := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC)
		prefix(t, root, t0)
		cliWrite(t, filepath.Join(root, "pfx/drive_c/game.exe"), []byte("MZ"))
		cliMust(t, os.MkdirAll(filepath.Join(root, "pfx/dosdevices"), 0o755))
		if target != "" {
			cliMust(t, os.Symlink(target, filepath.Join(root, "pfx/dosdevices/d:")))
		}
		r := scanOut(t, b, "--root", root)
		found := slices.ContainsFunc(r.Candidates, func(c ScanCandidate) bool {
			return c.Target == "pfx/drive_c/game.exe" && c.Label == "D" && c.From == FromDesktop
		})
		if found != (target == "../drive_c") {
			got, _ := json.MarshalIndent(r.Candidates, "", " ")
			t.Errorf("d: -> %q: D.lnk taken: %v\n%s", target, found, got)
		}
	}
}

func TestScanTimeRanOut(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	prefix(t, root, time.Now())
	t.Cleanup(func() { scanTime = 50 * time.Second })
	scanTime = 0
	code, out, _ := b.run("scan", "--root", root)
	if code != 0 || out != `{"candidates":[]}`+"\n" {
		t.Errorf("exit %d, %q", code, out)
	}
}

func TestScanPortable(t *testing.T) {
	b := newCLIBox(t)
	a := &App{ID: "ae2cd3ef4gh", Key: "ae2cd3ef4gh", Name: "Folder", Kind: KindWindows, Source: SourceFolder,
		Disk: "/var", FilesDisk: "/var", Files: []File{{"Game/game.exe", 2}}, State: StateReady, Phase: PhasePlay, Created: "2026-12-03T10:00:00Z"}
	root := b.add(a)
	cliWrite(t, filepath.Join(root, "files/Game/game.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "files/Game/unins000.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "files/Game/readme.txt"), []byte("hi"))
	cliWrite(t, filepath.Join(root, "files/Game/game.exe.vos-part"), []byte("MZ"))
	r := scanOut(t, b, "--root", root)
	if len(r.Candidates) != 1 || r.Candidates[0].Target != "files/Game/game.exe" || r.Candidates[0].From != FromFiles ||
		r.Candidates[0].Label != "game" || r.Candidates[0].Workdir != "files/Game" {
		t.Fatalf("candidates: %+v", r.Candidates)
	}
	if c, ok := AutoPick(r.Candidates, false); !ok || c.Target != "files/Game/game.exe" {
		t.Errorf("AutoPick: %+v, %v", c, ok)
	}
	cliWrite(t, filepath.Join(root, "files/Game/tools/editor.exe"), []byte("MZ"))
	if r := scanOut(t, b, "--root", root); len(r.Candidates) != 2 {
		t.Fatalf("two programs: %+v", r.Candidates)
	} else if _, ok := AutoPick(r.Candidates, false); ok {
		t.Error("AutoPick chose between two")
	}
}

func TestAutoPick(t *testing.T) {
	c := func(target, from string, isNew bool) ScanCandidate {
		return ScanCandidate{Candidate: Candidate{Target: target, From: from}, New: isNew}
	}
	for _, tc := range []struct {
		name  string
		cands []ScanCandidate
		want  string
	}{
		{"one made by the run", []ScanCandidate{c("a", FromStartMenu, true), c("b", FromStartMenu, false)}, "a"},
		{"two made by the run", []ScanCandidate{c("a", FromStartMenu, true), c("b", FromStartMenu, true)}, ""},
		{"none new, one in total", []ScanCandidate{c("a", FromStartMenu, false), c("b", FromDesktop, true)}, "a"},
		{"none new, two", []ScanCandidate{c("a", FromStartMenu, false), c("b", FromStartMenu, false)}, ""},
		{"no start menu, one desktop shortcut made by the run", []ScanCandidate{c("b", FromDesktop, true), c("c", FromDriveC, true)}, "b"},
		{"no start menu, two desktop shortcuts", []ScanCandidate{c("a", FromDesktop, true), c("b", FromDesktop, true)}, ""},
		{"no start menu, an older desktop shortcut", []ScanCandidate{c("b", FromDesktop, false)}, ""},
		{"two in the start menu, one on the desktop", []ScanCandidate{c("a", FromStartMenu, true), c("b", FromStartMenu, true), c("c", FromDesktop, true)}, ""},
		{"nothing", nil, ""},
	} {
		got, ok := AutoPick(tc.cands, true)
		if ok != (tc.want != "") || got.Target != tc.want {
			t.Errorf("%s: %q, %v", tc.name, got.Target, ok)
		}
	}
}

func TestScanCheck(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	prefix(t, root, time.Now())
	code, out, errs := b.run("scan", "--root", root, "--check", "pfx/drive_c/gog games/homm 3/heroes3.EXE")
	want := `{"candidate":{"target":"` + homm + `/HEROES3.exe","workdir":"` + homm + `","args":[],"label":"HEROES3","from":"typed"}}` + "\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, %q (%s)", code, out, errs)
	}
	for _, rel := range []string{
		homm + "/link.exe",
		homm + "/missing.exe",
		"pfx/drive_c/windows/system32/notepad.exe",
		"pfx/drive_c/Program Files/Linked/evil.exe",
		"files/../../outside/evil.exe",
		InstallingRel,
		"pfx/drive_c/GOG Games/HoMM 3",
		"files/setup.exe", // a setup's installer is never what its tile starts
	} {
		code, out, _ := b.run("scan", "--root", root, "--check", rel)
		if code != 1 || out != `{"refused":"not-a-program"}`+"\n" {
			t.Errorf("%s: exit %d, %q", rel, code, out)
		}
	}
}

func TestWindowsPaths(t *testing.T) {
	s := &scanner{root: "/var/home/vapor/.local/share/vaporos/apps/aq3x7kd2mwp"}
	for in, want := range map[string]string{
		`C:\Games\x.exe`:       "pfx/drive_c/Games/x.exe",
		`c:/Games//.\x.exe`:    "pfx/drive_c/Games/x.exe",
		`C:\Games\..\x.exe`:    "pfx/drive_c/x.exe",
		`C:\..\x.exe`:          "",
		`C:\`:                  "",
		`D:\x.exe`:             "",
		`\\server\share\x.exe`: "",
		`Z:\var\home\vapor\.local\share\vaporos\apps\aq3x7kd2mwp\files\x.exe`: "files/x.exe",
		`Z:\var\home\vapor\.local\share\vaporos\apps\aq3x7kd2mwp`:             "",
		`Z:\var\home\vapor\.local\share\vaporos\apps\ab2cd3ef4gh\x.exe`:       "",
		`Z:\etc\passwd`: "",
	} {
		parts, ok := s.windowsPath(in)
		if got := strings.Join(parts, "/"); ok != (want != "") || got != want {
			t.Errorf("windowsPath(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	// The install run's D: is C:.
	s.dIsC = true
	for in, want := range map[string]string{
		`D:\Games\x.exe`: "pfx/drive_c/Games/x.exe",
		`d:\..\x.exe`:    "",
		`E:\x.exe`:       "",
	} {
		parts, ok := s.windowsPath(in)
		if got := strings.Join(parts, "/"); ok != (want != "") || got != want {
			t.Errorf("with D: windowsPath(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for in, want := range map[string]string{
		`..\Tool\t.exe`:  "a/Tool/t.exe",
		`..\..\..\x.exe`: "",
		`C:\x.exe`:       "",
		`\x.exe`:         "",
		`t.exe`:          "a/b/t.exe",
	} {
		parts, ok := relWindowsPath([]string{"a", "b"}, in)
		if got := strings.Join(parts, "/"); ok != (want != "") || got != want {
			t.Errorf("relWindowsPath(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestLabelOf(t *testing.T) {
	for in, want := range map[string]string{
		"Heroes 3.lnk":  "Heroes 3",
		"GAME.EXE":      "GAME",
		"\x01Odd\xff":   "Odd\uFFFD",
		".lnk":          "Program",
		"tab\there.lnk": "tabhere",
	} {
		ext := ".lnk"
		if strings.HasSuffix(strings.ToLower(in), ".exe") {
			ext = ".exe"
		}
		if got := labelOf(in, ext); got != want {
			t.Errorf("labelOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExcludedName(t *testing.T) {
	for _, n := range []string{"unins000.exe", "Uninstall.exe", "vcredist_x64.exe", "VC_redist.x86.exe", "DXSETUP.exe",
		"dotNetFx40.exe", "UE4PrereqSetup_x64.exe", "GameCrashHandler.exe", "Uninstall Game.lnk"} {
		if !excludedName(n) {
			t.Errorf("%s offered", n)
		}
	}
	for _, n := range []string{"game.exe", "Heroes 3.lnk", "Launcher.exe"} {
		if excludedName(n) {
			t.Errorf("%s left out", n)
		}
	}
}

// Two shortcuts that start one program with other arguments are both
// offered, the plain one first, and the card asks.
func TestScanShortcutVariants(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	t0 := time.Now().Add(-time.Hour)
	at := func(rel string, data []byte) {
		p := filepath.Join(root, rel)
		cliWrite(t, p, data)
		cliMust(t, os.Chtimes(p, t0.Add(time.Minute), t0.Add(time.Minute)))
	}
	at(InstallingRel, nil)
	cliMust(t, os.Chtimes(filepath.Join(root, InstallingRel), t0, t0))
	at("pfx/drive_c/Game/Game.exe", []byte("MZ"))
	at(startMenu+"/Game/Game (Safe Mode).lnk", buildLnk(lnkSpec{local: `C:\Game\Game.exe`, args: "-safe"}))
	at(startMenu+"/Game/Game.lnk", buildLnk(lnkSpec{local: `C:\Game\Game.exe`}))
	r := scanOut(t, b, "--root", root)
	if len(r.Candidates) != 2 || r.Candidates[0].Label != "Game" || len(r.Candidates[0].Args) != 0 ||
		r.Candidates[1].Label != "Game (Safe Mode)" {
		t.Fatalf("candidates: %+v", r.Candidates)
	}
	if c, ok := AutoPick(r.Candidates, true); ok {
		t.Errorf("AutoPick chose %+v between a program and its variant", c)
	}
}

// Wine's and Proton's own programs in Program Files are no candidates.
func TestScanWineStubs(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	for _, rel := range []string{
		"pfx/drive_c/Program Files/Internet Explorer/iexplore.exe",
		"pfx/drive_c/Program Files (x86)/Windows NT/Accessories/wordpad.exe",
		"pfx/drive_c/Program Files/Windows Media Player/wmplayer.exe",
		"pfx/drive_c/Program Files (x86)/Steam/steam.exe",
		"pfx/drive_c/Program Files/Game/game.exe",
	} {
		cliWrite(t, filepath.Join(root, rel), []byte("MZ"))
	}
	r := scanOut(t, b, "--root", root)
	if len(r.Candidates) != 1 || r.Candidates[0].Target != "pfx/drive_c/Program Files/Game/game.exe" {
		t.Fatalf("candidates: %+v", r.Candidates)
	}
}

// The walk looks at a folder's files before its folders, so a large data
// folder does not hide the program beside it.
func TestScanFilesBeforeFolders(t *testing.T) {
	b := newCLIBox(t)
	a := &App{ID: "ae2cd3ef4gh", Key: "ae2cd3ef4gh", Name: "Folder", Kind: KindWindows, Source: SourceFolder,
		Disk: "/var", FilesDisk: "/var", Files: []File{{"Game/Game.exe", 2}}, State: StateReady, Phase: PhasePlay, Created: "2026-12-03T10:00:00Z"}
	root := b.add(a)
	t.Cleanup(func() { maxScanEntries = 20000 })
	maxScanEntries = 40
	for i := range 60 {
		cliWrite(t, filepath.Join(root, "files/Game/Data", fmt.Sprintf("f%02d.pak", i)), []byte("x"))
	}
	cliWrite(t, filepath.Join(root, "files/Game/Game.exe"), []byte("MZ"))
	r := scanOut(t, b, "--root", root)
	if len(r.Candidates) != 1 || r.Candidates[0].Target != "files/Game/Game.exe" {
		t.Fatalf("candidates: %+v", r.Candidates)
	}
}

// A .lnk whose LinkInfo Wine wrote in code page 1252: ™ comes through, and
// a '?' (a character 1252 cannot hold) matches the one name that fits.
func TestScanAnsiShortcut(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	cliWrite(t, filepath.Join(root, "pfx/drive_c/Tool™/foo.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "pfx/drive_c/Игра/game.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, startMenu+"/Foo.lnk"), buildLnk(lnkSpec{local: "C:\\Tool\u0099\\foo.exe"}))
	cliWrite(t, filepath.Join(root, startMenu+"/Game.lnk"), buildLnk(lnkSpec{local: `C:\????\game.exe`}))
	r := scanOut(t, b, "--root", root)
	var got []string
	for _, c := range r.Candidates {
		if c.From == FromStartMenu {
			got = append(got, c.Target)
		}
	}
	if !reflect.DeepEqual(got, []string{"pfx/drive_c/Tool™/foo.exe", "pfx/drive_c/Игра/game.exe"}) {
		t.Fatalf("start menu: %q", got)
	}
	// Two names that fit: no candidate from the shortcut.
	cliWrite(t, filepath.Join(root, "pfx/drive_c/Игрa/game.exe"), []byte("MZ"))
	r = scanOut(t, b, "--root", root)
	for _, c := range r.Candidates {
		if c.From == FromStartMenu && c.Label == "Game" {
			t.Fatalf("an ambiguous '?' gave %+v", c)
		}
	}
}

// The shortcut an Inno Setup under Wine leaves on the public desktop
// (FitGirl's): its one-NUL arguments are none, and it picks the program.
func TestScanInnoShortcut(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	cliWrite(t, filepath.Join(root, InstallingRel), nil)
	t0 := time.Now().Add(-time.Hour)
	cliMust(t, os.Chtimes(filepath.Join(root, InstallingRel), t0, t0))
	cliWrite(t, filepath.Join(root, "pfx/drive_c/Games/Some Game/Launcher.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "pfx/drive_c/Games/Some Game/game/game.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "pfx/drive_c/users/Public/Desktop/Some Game.lnk"),
		buildLnk(lnkFixtures["inno-no-args.lnk"].spec))
	r := scanOut(t, b, "--root", root)
	want := Candidate{Target: "pfx/drive_c/Games/Some Game/Launcher.exe", Workdir: "pfx/drive_c/Games/Some Game",
		Args: []string{}, Label: "Some Game", From: FromDesktop}
	if len(r.Candidates) != 2 || !reflect.DeepEqual(r.Candidates[0].Candidate, want) {
		got, _ := json.MarshalIndent(r.Candidates, "", " ")
		t.Fatalf("candidates:\n%s", got)
	}
	if c, ok := AutoPick(r.Candidates, true); !ok || c.Target != want.Target {
		t.Errorf("AutoPick: %+v, %v", c, ok)
	}
}

// C:\Games\ and C:\GOG Games\ hold what an installer without shortcuts
// leaves: the shallowest program of each top folder first, runtimes'
// folders and Windows' own never opened.
func TestScanDriveC(t *testing.T) {
	b := newCLIBox(t)
	root := b.add(installerApp())
	for _, rel := range []string{
		"pfx/drive_c/Games/Witcher/bin/x64/witcher3.exe",
		"pfx/drive_c/Games/Witcher/bin/x64/deep/more/tool.exe",
		"pfx/drive_c/Games/Witcher/_CommonRedist/vcredist/x.exe",
		"pfx/drive_c/Games/Witcher/EasyAntiCheat/start.exe",
		"pfx/drive_c/Games/Witcher/redist/setup.exe",
		"pfx/drive_c/GOG Games/Heroes/heroes.exe",
		"pfx/drive_c/windows/explorer.exe",
		"pfx/drive_c/users/steamuser/x.exe",
		"pfx/drive_c/ProgramData/y.exe",
		"pfx/drive_c/Program Files/Tool/tool.exe",
		"pfx/drive_c/top.exe",
	} {
		cliWrite(t, filepath.Join(root, rel), []byte("MZ"))
	}
	var got []string
	for _, c := range scanOut(t, b, "--root", root).Candidates {
		got = append(got, c.From+" "+c.Target)
	}
	want := []string{
		"program-files pfx/drive_c/Program Files/Tool/tool.exe",
		"drive-c pfx/drive_c/GOG Games/Heroes/heroes.exe",
		"drive-c pfx/drive_c/Games/Witcher/bin/x64/witcher3.exe",
		"drive-c pfx/drive_c/top.exe",
		"drive-c pfx/drive_c/Games/Witcher/bin/x64/deep/more/tool.exe",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("candidates\n%q\nwant\n%q", got, want)
	}

	// drive-c's budget is its own: a large Games folder leaves the others' alone.
	t.Cleanup(func() { maxDriveCEntries = 10000 })
	maxDriveCEntries = 3
	got = nil
	for _, c := range scanOut(t, b, "--root", root).Candidates {
		got = append(got, c.From+" "+c.Target)
	}
	if len(got) == 0 || got[0] != "program-files pfx/drive_c/Program Files/Tool/tool.exe" {
		t.Errorf("with drive-c's budget spent: %q", got)
	}
}
