package userapps

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestCleanName(t *testing.T) {
	good := map[string]string{
		"Heroes of Might and Magic 3": "Heroes of Might and Magic 3",
		"  Spaced  ":                  "Spaced",
		strings.Repeat("é", 60):       strings.Repeat("é", 60),
		"日本語のゲーム":                     "日本語のゲーム",
	}
	for in, want := range good {
		if got, err := CleanName(in); err != nil || got != want {
			t.Errorf("CleanName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "   ", "a\nb", "tab\there", "nul\x00", "\x7f", "x\u0085y",
		strings.Repeat("a", 61),
		strings.Repeat("日", 43), // 43 runes, 129 bytes
		"bad \xff utf8",
	} {
		if got, err := CleanName(in); err == nil {
			t.Errorf("CleanName(%q) = %q, want an error", in, got)
		}
	}
}

func TestUploadPaths(t *testing.T) {
	for _, p := range []string{
		"setup.exe", "setup_heroes_3_(12345)-1.bin", "Game/Data/level 1.pak", "Ünïcödé/ファイル.dat",
		"a,b;c&d^e%f.txt", strings.Repeat("d/", 15) + "f",
	} {
		if err := CheckUploadPath(p); err != nil {
			t.Errorf("CheckUploadPath(%q) = %v", p, err)
		}
	}
	for _, p := range []string{
		"", "/abs", "a//b", "a/", ".hidden", "dir/.git/x", "..", "a/../b", "./a", "a/./b",
		"trail ", "trail.", "dir /x", "a\\b", "a:b", "a*b", "a?b", `a"b`, "a<b", "a>b", "a|b",
		"ctl\x01", "x.vos-part", "x.VOS-PART", "bad\xffutf8",
		strings.Repeat("d/", 16) + "f",
		strings.Repeat("x", 256),
	} {
		if err := CheckUploadPath(p); err == nil {
			t.Errorf("CheckUploadPath(%q) passed", p)
		}
	}
	deep := strings.Repeat("d/", 31) + "f"
	if err := CheckEntryPath(deep); err != nil {
		t.Errorf("CheckEntryPath(32 deep) = %v", err)
	}
	if err := CheckEntryPath("d/" + deep); err == nil {
		t.Error("CheckEntryPath(33 deep) passed")
	}
}

func TestInstallerPath(t *testing.T) {
	for _, p := range []string{"setup.exe", "setup_heroes_3_(12345).EXE", "Disk 1/Setup [v1.2] ~'x'+.msi"} {
		if err := CheckInstallerPath(p); err != nil {
			t.Errorf("CheckInstallerPath(%q) = %v", p, err)
		}
	}
	for _, p := range []string{"a,b.exe", "a;b.exe", "a&b.exe", "a^b.exe", "100%.exe", "é.exe", "setup.bin", "x!.exe"} {
		if err := CheckInstallerPath(p); err == nil {
			t.Errorf("CheckInstallerPath(%q) passed", p)
		}
	}
}

func TestCheckTarget(t *testing.T) {
	for _, p := range []string{
		"pfx/drive_c/GOG Games/HoMM 3 Complete/HEROES3.exe", "files/game/Game.EXE", "files/x.exe",
		"pfx/drive_c/Program Files (x86)/Windows Games/x.exe",
	} {
		if err := CheckTarget(p, false); err != nil {
			t.Errorf("CheckTarget(%q) = %v", p, err)
		}
	}
	// A setup's files/ is never what it installed.
	for _, p := range []string{"files/x.exe", "files/setup/Game.exe"} {
		if err := CheckTarget(p, true); err == nil {
			t.Errorf("CheckTarget(%q) passed for a setup", p)
		}
	}
	if err := CheckTarget("pfx/drive_c/Games/x.exe", true); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"files", "files/setup"} {
		if err := CheckWorkdir(p, true); err == nil {
			t.Errorf("CheckWorkdir(%q) passed for a setup", p)
		}
		if err := CheckWorkdir(p, false); err != nil {
			t.Errorf("CheckWorkdir(%q) = %v", p, err)
		}
	}
	for _, p := range []string{
		"", "pfx/drive_c/windows/system32/cmd.exe", "pfx/drive_c/Windows/notepad.exe", "pfx/x.exe",
		"files/x.bat", ".vaporos/start", "files/.unpack-x/a.exe", "/files/a.exe", "files/../pfx/a.exe",
		"Files/a.exe", "drive_c/a.exe",
	} {
		if err := CheckTarget(p, false); err == nil {
			t.Errorf("CheckTarget(%q) passed", p)
		}
	}
	if err := CheckWorkdir("", true); err != nil {
		t.Error(err)
	}
	if err := CheckWorkdir("pfx/drive_c/Games", true); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"/abs", ".vaporos", "a/../b", "a/"} {
		if err := CheckWorkdir(p, false); err == nil {
			t.Errorf("CheckWorkdir(%q) passed", p)
		}
	}
}

func TestCheckArgs(t *testing.T) {
	for _, a := range [][]string{nil, {}, {"-windowed", "/skip intro", "--res=1920x1080", "日本"}, make16("x")} {
		if err := CheckArgs(a); err != nil {
			t.Errorf("CheckArgs(%q) = %v", a, err)
		}
	}
	for _, a := range [][]string{
		{""}, {`a"b`}, {"100%"}, {"a\nb"}, {strings.Repeat("x", 257)}, append(make16("x"), "y"), {"\xff"},
	} {
		if err := CheckArgs(a); err == nil {
			t.Errorf("CheckArgs(%q) passed", a)
		}
	}
}

func make16(s string) []string {
	out := make([]string, 16)
	for i := range out {
		out[i] = s
	}
	return out
}

func TestCheckFiles(t *testing.T) {
	gog := []File{{"setup_heroes.exe", 10}, {"setup_heroes-1.bin", 1 << 30}}
	cases := []struct {
		name      string
		source    string
		files     []File
		installer string
		ok        bool
	}{
		{"gog", SourceInstaller, gog, "setup_heroes.exe", true},
		{"msi", SourceInstaller, []File{{"Game.MSI", 5}}, "Game.MSI", true},
		{"installer missing", SourceInstaller, gog, "other.exe", false},
		{"installer case", SourceInstaller, gog, "SETUP_HEROES.exe", false},
		{"installer not exe", SourceInstaller, gog, "setup_heroes-1.bin", false},
		{"installer cmd chars", SourceInstaller, []File{{"a,b.exe", 1}}, "a,b.exe", false},
		{"exe", SourceExe, []File{{"Game.exe", 1}}, "", true},
		{"exe two", SourceExe, []File{{"Game.exe", 1}, {"b.exe", 1}}, "", false},
		{"exe not exe", SourceExe, []File{{"Game.bat", 1}}, "", false},
		{"exe with installer", SourceExe, []File{{"Game.exe", 1}}, "Game.exe", false},
		{"zip", SourceArchive, []File{{"Game.ZIP", 1}}, "", true},
		{"7z", SourceArchive, []File{{"Game.7z", 1}}, "", true},
		{"rar", SourceArchive, []File{{"Game.part1.rar", 1}}, "", true},
		{"iso", SourceArchive, []File{{"Disc.ISO", 1}}, "", true},
		{"setup in 7z", SourceInstallerArchive, []File{{"Game [FitGirl Repack].7z", 1}}, "", true},
		{"archive not archive", SourceArchive, []File{{"Game.tar", 1}}, "", false},
		{"archive two", SourceArchive, []File{{"a.zip", 1}, {"b.zip", 1}}, "", false},
		{"archive in folder", SourceInstallerArchive, []File{{"G/a.7z", 1}}, "", false},
		{"archive with installer", SourceInstallerArchive, []File{{"a.7z", 1}}, "setup/setup.exe", false},
		{"part2", SourceArchive, []File{{"Game.part2.rar", 1}}, "", false},
		{"part10", SourceArchive, []File{{"Game.part10.rar", 1}}, "", false},
		{"r00", SourceArchive, []File{{"Game.r00", 1}}, "", false},
		{"7z.001", SourceArchive, []File{{"Game.7z.001", 1}}, "", false},
		{"z01", SourceInstallerArchive, []File{{"Game.z01", 1}}, "", false},
		{"folder", SourceFolder, []File{{"G/a.dll", 1}, {"G/bin/g.exe", 0}}, "", true},
		{"folder without exe", SourceFolder, []File{{"G/a.dll", 1}}, "", false},
		{"twice case aside", SourceFolder, []File{{"G/a.exe", 1}, {"g/A.EXE", 1}}, "", false},
		{"file and folder", SourceFolder, []File{{"G/a", 1}, {"G/a/b.exe", 1}}, "", false},
		{"folder and file", SourceFolder, []File{{"G/A/b.exe", 1}, {"g/a", 1}}, "", false},
		{"none", SourceFolder, nil, "", false},
		{"negative", SourceExe, []File{{"Game.exe", -1}}, "", false},
		{"too big", SourceFolder, []File{{"a.exe", MaxTotalBytes}, {"b", 1}}, "", false},
		{"bad path", SourceFolder, []File{{"a.exe", 1}, {".DS_Store", 1}}, "", false},
		{"unknown source", "linux", []File{{"a.exe", 1}}, "", false},
	}
	for _, c := range cases {
		err := CheckFiles(c.source, c.files, c.installer)
		if (err == nil) != c.ok {
			t.Errorf("%s: CheckFiles = %v, want ok %v", c.name, err, c.ok)
		}
	}
	many := make([]File, MaxFiles+1)
	for i := range many {
		many[i] = File{Path: "f" + strings.Repeat("x", i%7) + "/" + itoa(i) + ".exe", Size: 1}
	}
	if err := CheckFiles(SourceFolder, many, ""); err == nil {
		t.Error("CheckFiles took more than MaxFiles")
	}
	if err := CheckFiles(SourceFolder, many[:MaxFiles], ""); err != nil {
		t.Errorf("CheckFiles(MaxFiles) = %v", err)
	}
}

func itoa(i int) string {
	const digits = "0123456789"
	if i < 10 {
		return digits[i : i+1]
	}
	return itoa(i/10) + digits[i%10:i%10+1]
}

func TestIsMultiPart(t *testing.T) {
	for name, want := range map[string]bool{
		"Game.part1.rar": false, "Game.part01.rar": false, "Game.part2.rar": true, "Game.PART02.RAR": true,
		"Game.part10.rar": true, "Game.r00": true, "Game.R99": true, "Game.7z.001": true, "Game.zip.002": true,
		"Game.z01": true, "Game.rar": false, "Game.7z": false, "Game.zip": false, "Game 2.iso": false,
	} {
		if got := IsMultiPart(name); got != want {
			t.Errorf("IsMultiPart(%q) = %v", name, got)
		}
	}
	for _, name := range []string{"Game.part2.rar", "Game.r00", "Game.7z.001", "Game.zip.002", "Game.z01"} {
		err := CheckFiles(SourceArchive, []File{{name, 1}}, "")
		if err == nil || err.Error() != ErrMultiPartText {
			t.Errorf("%s's refusal: %v", name, err)
		}
	}
}

// rankVectors are the cases RankInstallers and the page's rankInstallers
// share (testdata/rank-installers.json).
type rankVectors struct {
	Cases []struct {
		Name   string   `json:"name"`
		Source string   `json:"source"`
		Files  []File   `json:"files"`
		Want   []string `json:"want"`
	} `json:"cases"`
}

func TestRankInstallers(t *testing.T) {
	b, err := os.ReadFile("testdata/rank-installers.json")
	if err != nil {
		t.Fatal(err)
	}
	var v rankVectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range v.Cases {
		if got := RankInstallers(c.Source, c.Files); !slices.Equal(got, c.Want) {
			t.Errorf("%s: got %q, want %q", c.Name, got, c.Want)
		}
	}
}

func TestRankInstallersCap(t *testing.T) {
	var files []File
	for i := range 60 {
		files = append(files, File{Path: fmt.Sprintf("d%02d/setup.exe", i), Size: 1})
	}
	if got := RankInstallers(SourceInstaller, files); len(got) != MaxInstallers || got[0] != "d00/setup.exe" {
		t.Errorf("capped to %d: %q", len(got), got[:1])
	}
	files = files[:0]
	long := strings.Repeat("x", 128)
	for i := range 50 {
		files = append(files, File{Path: fmt.Sprintf("%s/%s/%s/%s/%02d.exe", long, long, long, long, i), Size: 1})
	}
	got := RankInstallers(SourceInstaller, files)
	if b, _ := json.Marshal(got); len(b) > MaxInstallersBytes || len(got) == 50 || len(got) == 0 {
		t.Errorf("%d installers in %d bytes", len(got), len(b))
	}
}

func TestIDsAndKeys(t *testing.T) {
	for _, s := range []string{"aq3x7kd2mwp", "aaaaaaaaaaa", "a2345672345"} {
		if !ValidID(s) || !ValidKey(s) {
			t.Errorf("%q should be a valid id and key", s)
		}
	}
	for _, s := range []string{"", "bq3x7kd2mwp", "aq3x7kd2mw", "aq3x7kd2mwpp", "aQ3x7kd2mwp", "aq3x7kd1mwp", "aq3x7kd8mwp"} {
		if ValidID(s) {
			t.Errorf("ValidID(%q)", s)
		}
	}
	for _, s := range []string{"aq3x7kd2mwp-1", "aq3x7kd2mwp-999", "aq3x7kd2mwp-10"} {
		if !ValidKey(s) || keyID(s) != "aq3x7kd2mwp" {
			t.Errorf("ValidKey(%q)", s)
		}
	}
	for _, s := range []string{"aq3x7kd2mwp-0", "aq3x7kd2mwp-01", "aq3x7kd2mwp-1000", "aq3x7kd2mwp-", "aq3x7kd2mwp-x"} {
		if ValidKey(s) {
			t.Errorf("ValidKey(%q)", s)
		}
	}
}

// FuzzUploadPath checks that a path the rule takes stays beneath the
// root and inside its limits, whatever the input.
func FuzzUploadPath(f *testing.F) {
	for _, s := range []string{"setup.exe", "a/b/c.exe", "../x", "a/./b", ".x", "a\\b", "x.vos-part", "é/日.bin", "a ", "a/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		if CheckEntryPath(p) != nil {
			if CheckUploadPath(p) == nil {
				t.Fatalf("%q: an upload path the entry rule refuses", p)
			}
			return
		}
		if path.Clean(p) != p || path.IsAbs(p) || p == "." || strings.HasPrefix(p, "../") || p == ".." {
			t.Fatalf("%q passed but is not a clean relative path", p)
		}
		if !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) || strings.ContainsAny(p, `\:*?"<>|`) {
			t.Fatalf("%q passed with a character Windows refuses", p)
		}
		parts := strings.Split(p, "/")
		if len(parts) > MaxEntryDepth || len(p) > MaxPathBytes {
			t.Fatalf("%q passed beyond the limits", p)
		}
		for _, c := range parts {
			if c[0] == '.' || c[len(c)-1] == ' ' || c[len(c)-1] == '.' {
				t.Fatalf("%q passed with component %q", p, c)
			}
		}
		if CheckInstallerPath(p) == nil && strings.ContainsAny(p, "%&^,;!") {
			t.Fatalf("installer %q holds a cmd character", p)
		}
		if CheckTarget(p, false) == nil && !strings.HasPrefix(p, "pfx/drive_c/") && !strings.HasPrefix(p, "files/") {
			t.Fatalf("%q passed as a target outside pfx/drive_c/ and files/", p)
		}
		if CheckTarget("files/"+p, true) == nil {
			t.Fatalf("files/%q passed as a setup's target", p)
		}
		if CheckTarget("files/"+p, false) == nil && (!IsExe(p) || strings.HasPrefix(strings.ToLower(p), "pfx/drive_c/windows/")) {
			t.Fatalf("files/%q passed as a target", p)
		}
	})
}

// FuzzName checks that a cleaned name is what Steam's shortcut takes.
func FuzzName(f *testing.F) {
	for _, s := range []string{"Game", " x ", "", "a\x00", strings.Repeat("日", 50), " "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		n, err := CleanName(s)
		if err != nil {
			return
		}
		if n == "" || len(n) > MaxNameBytes || utf8.RuneCountInString(n) > MaxNameRunes || !utf8.ValidString(n) ||
			strings.ContainsFunc(n, unicode.IsControl) || strings.TrimSpace(n) != n {
			t.Fatalf("CleanName(%q) = %q", s, n)
		}
		if again, err := CleanName(n); err != nil || again != n {
			t.Fatalf("CleanName is not stable on %q", n)
		}
	})
}

// FuzzArgs checks that taken arguments carry nothing cmd or a shell
// would expand.
func FuzzArgs(f *testing.F) {
	f.Add("-windowed", "x")
	f.Add(`"`, "%PATH%")
	f.Fuzz(func(t *testing.T, a, b string) {
		if CheckArgs([]string{a, b}) != nil {
			return
		}
		for _, s := range []string{a, b} {
			if s == "" || len(s) > MaxArgBytes || strings.ContainsAny(s, `"%`) || !utf8.ValidString(s) ||
				strings.ContainsFunc(s, unicode.IsControl) {
				t.Fatalf("CheckArgs took %q", s)
			}
		}
	})
}
