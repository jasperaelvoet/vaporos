package userapps

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain is also `vos apps bsdtar`, the sandboxed re-exec unpack starts
// as /proc/self/exe on Linux: the test binary is that executable then.
// A child that a test starts as this binary with VOS_TEST_PROBE runs
// that probe of testProbes instead.
func TestMain(m *testing.M) {
	if p := testProbes[os.Getenv("VOS_TEST_PROBE")]; p != nil {
		os.Exit(p())
	}
	if len(os.Args) >= 3 && os.Args[1] == "apps" && os.Args[2] == "bsdtar" {
		os.Exit(runCLI(context.Background(), os.Args[2:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// testProbes are what a child of a test may run (VOS_TEST_PROBE).
var testProbes = map[string]func() int{}

// hostBsdtar is a bsdtar to make fixtures with and, off Linux, to run:
// bsdtar, else a tar that is one. On Linux the re-exec runs bsdtarPath,
// /usr/bin/bsdtar, which must then be there.
func hostBsdtar() string {
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/usr/bin/bsdtar"); err == nil {
			return "/usr/bin/bsdtar"
		}
		return ""
	}
	if p, err := exec.LookPath("bsdtar"); err == nil {
		return p
	}
	if p, err := exec.LookPath("tar"); err == nil {
		if out, _ := exec.Command(p, "--version").Output(); bytes.HasPrefix(out, []byte("bsdtar")) {
			return p
		}
	}
	return ""
}

// needBsdtar points bsdtarPath at the host's bsdtar, or skips (fails on
// CI, which installs it).
func needBsdtar(t *testing.T) string {
	t.Helper()
	p := hostBsdtar()
	if p == "" {
		if os.Getenv("CI") == "true" {
			t.Fatal("bsdtar is not installed; CI installs libarchive-tools")
		}
		t.Skip("bsdtar is not installed")
	}
	if runtime.GOOS == "linux" && landlockABI() == 0 {
		t.Skip("no Landlock: the re-exec runs no bsdtar")
	}
	old := bsdtarPath
	bsdtarPath = p
	t.Cleanup(func() { bsdtarPath = old })
	return p
}

// makeArchive writes the files (path: body; a body "=>x" hardlinks to x)
// into a folder and archives it with bsdtar in format ("7zip",
// "iso9660", "zip"), from inside the folder, as the person's computer
// would.
func makeArchive(t *testing.T, bsdtar, format string, files map[string]string) []byte {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	var links [][2]string
	for p, body := range files {
		full := filepath.Join(src, p)
		cliMust(t, os.MkdirAll(filepath.Dir(full), 0o755))
		if target, ok := strings.CutPrefix(body, "=>"); ok {
			links = append(links, [2]string{filepath.Join(src, target), full})
			continue
		}
		cliMust(t, os.WriteFile(full, []byte(body), 0o644))
	}
	for _, l := range links {
		cliMust(t, os.Link(l[0], l[1]))
	}
	out := filepath.Join(dir, "out")
	cmd := exec.Command(bsdtar, "-c", "-f", out, "--format", format, "-C", src, ".")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bsdtar --format %s: %v: %s", format, err, b)
	}
	b, err := os.ReadFile(out)
	cliMust(t, err)
	return b
}

// archiveApp records an app of source whose one upload is name, holding
// data, as Finish leaves it (unpacking).
func (b *cliBox) archiveApp(source, name string, data []byte) string {
	b.t.Helper()
	a := portable()
	a.Name, a.Source, a.State, a.Files = "Archived", source, StateUnpacking, []File{{name, int64(len(data))}}
	if source == SourceInstallerArchive {
		a.Phase = PhaseInstall
	}
	root := b.add(a)
	cliWrite(b.t, filepath.Join(root, "files", name), data)
	return root
}

func (b *cliBox) unpack(root, name string) (int, string, string) {
	return b.run("unpack", "--files-root", root, "--archive="+name)
}

// wantRefused checks a refusal and that files/ holds only the archive.
func wantRefused(t *testing.T, root, name, code string, exit int, out, errs string) {
	t.Helper()
	if exit != 1 || out != `{"refused":"`+code+`"}`+"\n" {
		t.Fatalf("exit %d, %q, stderr %q; want %s", exit, out, errs, code)
	}
	names, _ := os.ReadDir(filepath.Join(root, "files"))
	if len(names) != 1 || names[0].Name() != name {
		t.Errorf("files/ holds %v, want only the archive", names)
	}
}

func TestUnpack7z(t *testing.T) {
	bsdtar := needBsdtar(t)
	b := newCLIBox(t)
	big := strings.Repeat("level data ", 40000)
	data := makeArchive(t, bsdtar, "7zip", map[string]string{
		"Game/game.exe":        "MZ game",
		"Game/data/level1.pak": big,
		"Game/Docs/readme.txt": "hi",
		"Game/.DS_Store":       "junk",
		"__MACOSX/._x":         "junk",
	})
	root := b.archiveApp(SourceArchive, "My Game.part1.7z", data)
	code, out, errs := b.unpack(root, "My Game.part1.7z")
	var res UnpackResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
	}
	if want := int64(len("MZ game") + len(big) + 2); res.Bytes != want || res.Installers != nil {
		t.Errorf("result %+v, want %d bytes and no installers", res, want)
	}
	files := filepath.Join(root, "files")
	names, _ := os.ReadDir(files)
	if len(names) != 1 || names[0].Name() != "My Game" {
		t.Fatalf("files/ holds %v, want only My Game/", names)
	}
	for rel, body := range map[string]string{"Game/game.exe": "MZ game", "Game/data/level1.pak": big, "Game/Docs/readme.txt": "hi"} {
		p := filepath.Join(files, "My Game", rel)
		got, err := os.ReadFile(p)
		if err != nil || string(got) != body {
			t.Errorf("%s: %d bytes, %v", rel, len(got), err)
			continue
		}
		if fi, _ := os.Lstat(p); fi.Mode() != 0o644 || fi.ModTime().After(time.Now()) {
			t.Errorf("%s: %v, %v", rel, fi.Mode(), fi.ModTime())
		}
	}
	for _, rel := range []string{"Game", "Game/data", "Game/Docs"} {
		if fi, err := os.Lstat(filepath.Join(files, "My Game", rel)); err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v %v", rel, fi, err)
		}
	}
	for _, rel := range []string{"Game/.DS_Store", "__MACOSX"} {
		if _, err := os.Lstat(filepath.Join(files, "My Game", rel)); err == nil {
			t.Errorf("%s was written", rel)
		}
	}
}

// An ISO's stream starts with ./ and gives a file it holds twice as a
// hardlink, which becomes a copy.
func TestUnpackISO(t *testing.T) {
	bsdtar := needBsdtar(t)
	b := newCLIBox(t)
	data := makeArchive(t, bsdtar, "iso9660", map[string]string{
		"SETUP.EXE":       "MZ setup",
		"DATA/DISK1.CAB":  "cab bytes",
		"DATA/COPY.CAB":   "=>DATA/DISK1.CAB",
		"DATA/SUB/A.TXT":  "a",
		"README.TXT":      "read me",
		"DATA/EMPTY.TXT":  "",
		"DATA/SUB/B.TXT":  "b",
		"DATA/SUB/C.TXT":  "=>DATA/SUB/B.TXT",
		"DATA/SUB2/D.TXT": "d",
	})
	root := b.archiveApp(SourceInstallerArchive, "Disc.iso", data)
	code, out, errs := b.unpack(root, "Disc.iso")
	var res UnpackResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
	}
	if !slices.Equal(res.Installers, []string{"setup/SETUP.EXE"}) {
		t.Errorf("installers %q", res.Installers)
	}
	setup := filepath.Join(root, "files", "setup")
	for rel, body := range map[string]string{"SETUP.EXE": "MZ setup", "DATA/DISK1.CAB": "cab bytes",
		"DATA/COPY.CAB": "cab bytes", "DATA/SUB/C.TXT": "b", "DATA/EMPTY.TXT": ""} {
		got, err := os.ReadFile(filepath.Join(setup, rel))
		if err != nil || string(got) != body {
			t.Errorf("%s: %q, %v", rel, got, err)
		}
	}
	var a, c os.FileInfo
	a, _ = os.Lstat(filepath.Join(setup, "DATA/DISK1.CAB"))
	c, _ = os.Lstat(filepath.Join(setup, "DATA/COPY.CAB"))
	if a == nil || c == nil || os.SameFile(a, c) {
		t.Error("the hardlink is not a copy of its own")
	}
	if _, err := os.Lstat(filepath.Join(root, "files", "Disc.iso")); err == nil {
		t.Error("the archive stayed")
	}
}

// A setup's archive whose entries share one top folder (a repack zipped
// with its folder) unpacks into files/setup without it.
func TestUnpackInstallerArchive(t *testing.T) {
	bsdtar := needBsdtar(t)
	for _, format := range []string{"7zip", "zip"} {
		t.Run(format, func(t *testing.T) {
			b := newCLIBox(t)
			data := makeArchive(t, bsdtar, format, map[string]string{
				"Cyberpunk 2077, v2.21 [FitGirl Repack]/setup.exe":         "MZ setup",
				"Cyberpunk 2077, v2.21 [FitGirl Repack]/fg-01.bin":         "bin",
				"Cyberpunk 2077, v2.21 [FitGirl Repack]/MD5/QuickSFV.EXE":  "MZ sfv",
				"Cyberpunk 2077, v2.21 [FitGirl Repack]/MD5/fitgirl.md5":   "md5",
				"Cyberpunk 2077, v2.21 [FitGirl Repack]/Redist/a,b.exe":    "MZ",
				"Cyberpunk 2077, v2.21 [FitGirl Repack]/.hidden/setup.exe": "MZ",
			})
			name := "repack.7z"
			if format == "zip" {
				name = "repack.zip"
			}
			root := b.archiveApp(SourceInstallerArchive, name, data)
			code, out, errs := b.unpack(root, name)
			var res UnpackResult
			if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
				t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
			}
			if want := []string{"setup/setup.exe", "setup/MD5/QuickSFV.EXE"}; !slices.Equal(res.Installers, want) {
				t.Errorf("installers %q, want %q", res.Installers, want)
			}
			files := filepath.Join(root, "files")
			names, _ := os.ReadDir(files)
			if len(names) != 1 || names[0].Name() != "setup" {
				t.Fatalf("files/ holds %v, want only setup/", names)
			}
			if got, _ := os.ReadFile(filepath.Join(files, "setup", "MD5", "QuickSFV.EXE")); string(got) != "MZ sfv" {
				t.Errorf("QuickSFV.EXE: %q", got)
			}
			if !strings.Contains(out, `"installers":[`) {
				t.Errorf("line %q", out)
			}
		})
	}
}

// Two top entries stay as they are; none of them an installer is an
// empty list, which vosd makes no-installer.
func TestUnpackInstallerArchiveNoTop(t *testing.T) {
	b := newCLIBox(t)
	root := b.archiveApp(SourceInstallerArchive, "game.zip", testZip(t,
		zipItem{name: "Game/readme.txt", body: "hi"}, zipItem{name: "other.txt", body: "x"}))
	code, out, errs := b.unpack(root, "game.zip")
	if code != 0 || out != `{"bytes":3,"installers":[]}`+"\n" {
		t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
	}
	if _, err := os.Lstat(filepath.Join(root, "files", "setup", "Game", "readme.txt")); err != nil {
		t.Error(err)
	}
	code, out, errs = b.run("installers", "--files-root", root)
	if code != 0 || out != `{"bytes":3,"installers":[]}`+"\n" {
		t.Fatalf("installers: exit %d, %q, %q", code, out, errs)
	}
	cliWrite(t, filepath.Join(root, "files", "setup", "Game", "Setup.exe"), []byte("MZ"))
	cliWrite(t, filepath.Join(root, "files", "setup", "a/b/c/d/e/f/g/deep.exe"), []byte("MZ"))
	code, out, _ = b.run("installers", "--files-root", root)
	if code != 0 || out != `{"bytes":7,"installers":["setup/Game/Setup.exe"]}`+"\n" {
		t.Fatalf("installers: exit %d, %q", code, out)
	}
}

// libarchive reads mtree text as an archive of files named in it: what
// is not the archive its name says is refused before bsdtar sees it.
func TestUnpackMtreeRefused(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.txt")
	cliMust(t, os.WriteFile(secret, []byte("password"), 0o644))
	mtree := []byte("#mtree\n./x type=file contents=" + secret + "\n")
	sevenHead := make([]byte, 32)
	copy(sevenHead, []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C, 0, 4})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(mtree)
	cliMust(t, zw.Close())
	for name, data := range map[string][]byte{
		"evil.7z":  mtree,
		"evil.iso": mtree,
		// mtree hidden from the #mtree check before an ISO 9660 descriptor
		"gz.iso":   isoAfter(gz.Bytes()),
		"uu.iso":   isoAfter([]byte("begin 644 x\n" + uuencoded(mtree) + "`\nend\n")),
		"text.iso": isoAfter([]byte(strings.Repeat("./x type=file contents="+secret+"\n", 100))),
		"evil.zip": mtree,
		"evil.rar": mtree,
		"poly.7z":  append(sevenHead, mtree...),
		"poly.zip": append([]byte("PK\x03\x04"), mtree...),
	} {
		t.Run(name, func(t *testing.T) {
			b := newCLIBox(t)
			root := b.archiveApp(SourceArchive, name, data)
			code, out, errs := b.unpack(root, name)
			wantRefused(t, root, name, ErrBadArchive, code, out, errs)
		})
	}
}

// isoAfter is an image whose system area starts with head, its primary
// ISO 9660 descriptor at sector 16.
func isoAfter(head []byte) []byte {
	b := udfSectors("CD001")
	copy(b, head)
	return b
}

// uuencoded is b's uuencoded lines.
func uuencoded(b []byte) string {
	var out strings.Builder
	enc := func(c byte) byte {
		if c&0x3F == 0 {
			return '`'
		}
		return c&0x3F + 0x20
	}
	for len(b) > 0 {
		n := min(len(b), 45)
		line := append(slices.Clone(b[:n]), 0, 0)
		out.WriteByte(enc(byte(n)))
		for i := 0; i < n; i += 3 {
			out.Write([]byte{enc(line[i] >> 2), enc(line[i]<<4 | line[i+1]>>4), enc(line[i+1]<<2 | line[i+2]>>6), enc(line[i+2])})
		}
		out.WriteByte('\n')
		b = b[n:]
	}
	return out.String()
}

func TestUnpackBroken7z(t *testing.T) {
	bsdtar := needBsdtar(t)
	data := makeArchive(t, bsdtar, "7zip", map[string]string{"a.bin": strings.Repeat("abcdefgh", 50000)})
	// Cut short, its header lies past its end: one of several parts.
	b := newCLIBox(t)
	root := b.archiveApp(SourceArchive, "cut.7z", data[:len(data)/2])
	code, out, errs := b.unpack(root, "cut.7z")
	wantRefused(t, root, "cut.7z", ErrMultiPart, code, out, errs)
	// Its packed bytes damaged, bsdtar fails.
	bad := slices.Clone(data)
	for i := 40; i < 200; i++ {
		bad[i] ^= 0x5a
	}
	b = newCLIBox(t)
	root = b.archiveApp(SourceArchive, "bad.7z", bad)
	code, out, errs = b.unpack(root, "bad.7z")
	wantRefused(t, root, "bad.7z", ErrBadArchive, code, out, errs)
}

// A zip with a method Go does not read (bzip2) goes through bsdtar; LZMA
// that is not LZMA fails there.
func TestUnpackZipOtherMethods(t *testing.T) {
	needBsdtar(t)
	bz, err := exec.LookPath("bzip2")
	if err != nil {
		t.Skip("bzip2 is not installed")
	}
	body := strings.Repeat("bzip2 body ", 1000)
	cmd := exec.Command(bz, "-c")
	cmd.Stdin = strings.NewReader(body)
	packed, err := cmd.Output()
	cliMust(t, err)
	raw := func(name string, method uint16, data []byte, body string) zipItem {
		return zipItem{raw: &zip.FileHeader{Name: name, Method: method, CRC32: crc32.ChecksumIEEE([]byte(body)),
			CompressedSize64: uint64(len(data)), UncompressedSize64: uint64(len(body)), Modified: zipTime}, body: string(data)}
	}
	b := newCLIBox(t)
	root := b.archiveApp(SourceArchive, "bz.zip", testZip(t, raw("Game/game.exe", 12, packed, body), zipItem{name: "Game/a.txt", body: "a"}))
	code, out, errs := b.unpack(root, "bz.zip")
	if code != 0 || !strings.HasPrefix(out, `{"bytes":`) {
		t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "files", "bz", "Game", "game.exe")); string(got) != body {
		t.Errorf("game.exe: %d bytes", len(got))
	}
	b = newCLIBox(t)
	root = b.archiveApp(SourceArchive, "lzma.zip", testZip(t, raw("a.txt", 14, []byte("xxxx"), "xxxx")))
	code, out, errs = b.unpack(root, "lzma.zip")
	wantRefused(t, root, "lzma.zip", ErrBadArchive, code, out, errs)
}

// A zip name without the UTF-8 flag is code page 437 on bsdtar's path
// too (a bzip2 entry, which Go does not read), a flagged one UTF-8.
func TestUnpackZipCP437ViaBsdtar(t *testing.T) {
	needBsdtar(t)
	bz, err := exec.LookPath("bzip2")
	if err != nil {
		t.Skip("bzip2 is not installed")
	}
	body := "MZ game"
	cmd := exec.Command(bz, "-c")
	cmd.Stdin = strings.NewReader(body)
	packed, err := cmd.Output()
	cliMust(t, err)
	raw := func(name string, utf8 bool) zipItem {
		var flags uint16 // CreateRaw sets no flag of its own
		if utf8 {
			flags = 0x800
		}
		return zipItem{raw: &zip.FileHeader{Name: name, Method: 12, Flags: flags, CRC32: crc32.ChecksumIEEE([]byte(body)),
			CompressedSize64: uint64(len(packed)), UncompressedSize64: uint64(len(body)), Modified: zipTime}, body: string(packed)}
	}
	b := newCLIBox(t)
	root := b.archiveApp(SourceArchive, "oem.zip", testZip(t, raw("Game/\x81ber.exe", false), raw("Game/Café.txt", true)))
	code, out, errs := b.unpack(root, "oem.zip")
	if code != 0 || !strings.HasPrefix(out, `{"bytes":`) {
		t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
	}
	for _, n := range []string{"über.exe", "Café.txt"} {
		if got, err := os.ReadFile(filepath.Join(root, "files", "oem", "Game", n)); err != nil || string(got) != body {
			t.Errorf("%s: %q, %v", n, got, err)
		}
	}
}

// udfSectors is a disc image's sectors 16 on: descriptors by identifier.
func udfSectors(ids ...string) []byte {
	b := make([]byte, 40*isoSector)
	for i, id := range ids {
		off := (16 + i) * isoSector
		b[off] = 0
		if id == "CD001" {
			b[off] = 1
		}
		copy(b[off+1:], id)
		b[off+6] = 1
	}
	return b
}

func TestSniff(t *testing.T) {
	sevenZ := func(off, n uint64, size int) []byte {
		b := make([]byte, size)
		copy(b, []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C, 0, 4})
		binary.LittleEndian.PutUint64(b[12:], off)
		binary.LittleEndian.PutUint64(b[20:], n)
		return b
	}
	eocd := func(disk uint16) []byte {
		b := append([]byte("PK\x03\x04"), make([]byte, 30)...)
		e := make([]byte, 22)
		copy(e, "PK\x05\x06")
		binary.LittleEndian.PutUint16(e[4:], disk)
		return append(b, e...)
	}
	rar5 := func(archiveFlags byte, withExtra bool) []byte {
		b := []byte("Rar!\x1A\x07\x01\x00")
		b = append(b, 0, 0, 0, 0) // CRC32
		flags := byte(0)
		if withExtra {
			flags = 1
		}
		b = append(b, 5, 1, flags) // size, type main, flags
		if withExtra {
			b = append(b, 3)
		}
		return append(b, archiveFlags, 0, 0, 0)
	}
	rar4 := func(flags uint16) []byte {
		b := []byte("Rar!\x1A\x07\x00")
		b = append(b, 0, 0, 0x73, byte(flags), byte(flags>>8), 13, 0)
		return append(b, make([]byte, 20)...)
	}
	for name, tc := range map[string]struct {
		ext  string
		data []byte
		code string
		nsr  bool
	}{
		"zip":               {".zip", eocd(0), "", false},
		"zip spanned":       {".zip", eocd(1), ErrMultiPart, false},
		"zip split start":   {".zip", append([]byte("PK\x07\x08"), eocd(0)...), ErrBadArchive, false},
		"7z":                {".7z", sevenZ(100, 20, 152), "", false},
		"7z part":           {".7z", sevenZ(100, 20, 151), ErrMultiPart, false},
		"7z huge offset":    {".7z", sevenZ(1<<63, 1<<63, 64), ErrMultiPart, false},
		"7z short":          {".7z", []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}, ErrBadArchive, false},
		"rar5":              {".rar", rar5(0, false), "", false},
		"rar5 extra":        {".rar", rar5(0, true), "", false},
		"rar5 volume":       {".rar", rar5(1, false), ErrMultiPart, false},
		"rar5 volume extra": {".rar", rar5(1, true), ErrMultiPart, false},
		"rar4":              {".rar", rar4(0x0002), "", false},
		"rar4 volume":       {".rar", rar4(0x0001), ErrMultiPart, false},
		"rar junk":          {".rar", []byte("Rar? not a rar"), ErrBadArchive, false},
		"iso":               {".iso", udfSectors("CD001"), "", false},
		"iso bridge":        {".iso", udfSectors("CD001", "BEA01", "NSR02", "TEA01"), "", true},
		"udf":               {".iso", udfSectors("BEA01", "NSR03", "TEA01"), ErrUDFDisc, true},
		"nsr without bea":   {".iso", udfSectors("NSR03"), ErrBadArchive, false},
		"iso empty":         {".iso", make([]byte, 100), ErrBadArchive, false},
		"zip not zip":       {".zip", []byte("MZ\x90\x00"), ErrBadArchive, false},
		"iso gzip":          {".iso", isoAfter([]byte{0x1F, 0x8B, 8, 0}), ErrBadArchive, false},
		"iso xz":            {".iso", isoAfter([]byte{0xFD, '7', 'z', 'X', 'Z', 0}), ErrBadArchive, false},
		"iso zstd":          {".iso", isoAfter([]byte{0x28, 0xB5, 0x2F, 0xFD}), ErrBadArchive, false},
		"iso uuencode":      {".iso", isoAfter([]byte("begin 644 x\n")), ErrBadArchive, false},
		"iso base64":        {".iso", isoAfter([]byte("begin-base64 644 x\n")), ErrBadArchive, false},
		"iso text":          {".iso", isoAfter([]byte("./x type=file contents=/etc/passwd\n")), ErrBadArchive, false},
		"iso blank line":    {".iso", isoAfter([]byte("\n\x00")), ErrBadArchive, false},
		"iso mbr":           {".iso", isoAfter([]byte{0x33, 0xED, 0x90, 0x90}), "", false},
		"iso jmp":           {".iso", isoAfter([]byte{0xEB, 0x63, 0x90}), "", false},
		"iso apple":         {".iso", isoAfter([]byte("ER\x08\x00")), "", false},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "a"+tc.ext)
			cliMust(t, os.WriteFile(p, tc.data, 0o644))
			f, err := os.Open(p)
			cliMust(t, err)
			defer f.Close()
			s, err := sniff(f, int64(len(tc.data)), tc.ext)
			if code := jobCode(err, ""); code != tc.code || (err == nil && s.nsr != tc.nsr) {
				t.Errorf("sniff = %+v, %v; want code %q nsr %v", s, err, tc.code, tc.nsr)
			}
		})
	}
}

// A bridge disc whose ISO 9660 side holds little of the image is a UDF
// disc VaporOS cannot read; with its files there it unpacks.
func TestUnpackUDFStub(t *testing.T) {
	bsdtar := needBsdtar(t)
	iso := makeArchive(t, bsdtar, "iso9660", map[string]string{"README.TXT": "This disc needs UDF."})
	// Sectors the writer leaves empty take a UDF recognition sequence.
	free := []int{}
	for i := 19; i < 32 && len(free) < 2; i++ {
		if bytes.Count(iso[i*isoSector:(i+1)*isoSector], []byte{0}) == isoSector {
			free = append(free, i)
		}
	}
	if len(free) < 2 {
		t.Skip("no empty sectors in this bsdtar's ISO for a UDF sequence")
	}
	for i, id := range []string{"BEA01", "NSR02"} {
		copy(iso[free[i]*isoSector+1:], id)
		iso[free[i]*isoSector+6] = 1
	}
	b := newCLIBox(t)
	root := b.archiveApp(SourceArchive, "bridge.iso", iso)
	if code, out, errs := b.unpack(root, "bridge.iso"); code != 1 || out != `{"refused":"udf-disc"}`+"\n" {
		// The tree holds far less than half of the image.
		t.Fatalf("exit %d, %q, %q", code, out, errs)
	}
	big := makeArchive(t, bsdtar, "iso9660", map[string]string{"DATA.BIN": strings.Repeat("x", 600000)})
	for i, id := range []string{"BEA01", "NSR02"} {
		copy(big[free[i]*isoSector+1:], id)
		big[free[i]*isoSector+6] = 1
	}
	b = newCLIBox(t)
	root = b.archiveApp(SourceArchive, "full.iso", big)
	if code, out, errs := b.unpack(root, "full.iso"); code != 0 {
		t.Fatalf("a bridge disc with its files: exit %d, %q, %q", code, out, errs)
	}
}

// fakeTar is a tar stream with the entries (name: body, a name ending in
// / a folder).
func fakeTar(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e[0], Mode: 0o644, Size: int64(len(e[1])), Typeflag: tar.TypeReg, ModTime: zipTime}
		if strings.HasSuffix(e[0], "/") {
			h.Typeflag, h.Size, h.Mode = tar.TypeDir, 0, 0o755
		}
		cliMust(t, w.WriteHeader(h))
		_, err := w.Write([]byte(e[1]))
		cliMust(t, err)
	}
	cliMust(t, w.Close())
	return buf.Bytes()
}

// fakeBsdtar makes unpack run sh with script instead of bsdtar; $TAR is
// a file holding stream.
func fakeBsdtar(t *testing.T, stream []byte, script string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stream.tar")
	cliMust(t, os.WriteFile(p, stream, 0o644))
	old := newBsdtarCmd
	t.Cleanup(func() { newBsdtarCmd = old })
	newBsdtarCmd = func(ctx context.Context, _ *os.File, _ bool) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		cmd.Env = []string{"TAR=" + p, "PATH=/usr/bin:/bin"}
		return cmd
	}
}

// a7z passes the magic check without bsdtar: a 7z whose header is empty.
func a7z() []byte {
	b := make([]byte, 32)
	copy(b, []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C, 0, 4})
	return b
}

func TestBsdtarOutcome(t *testing.T) {
	good := fakeTar(t, [2]string{"./", ""}, [2]string{"./Game/game.exe", "MZ"}, [2]string{"./Game/", ""})
	for name, tc := range map[string]struct {
		stream []byte
		script string
		code   string
		limit  time.Duration
	}{
		"ok":                 {good, `cat "$TAR"`, "", 0},
		"warning":            {good, `cat "$TAR"; echo "bsdtar: something odd" >&2`, ErrBadArchive, 0},
		"exit 1":             {good, `cat "$TAR"; exit 1`, ErrBadArchive, 0},
		"cut short":          {good[:600], `cat "$TAR"`, ErrBadArchive, 0},
		"symlink":            {tarWith(t, &tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}), `cat "$TAR"`, ErrBadArchive, 0},
		"device":             {tarWith(t, &tar.Header{Name: "dev", Typeflag: tar.TypeChar}), `cat "$TAR"`, ErrBadArchive, 0},
		"slip":               {fakeTar(t, [2]string{"../evil.txt", "x"}), `cat "$TAR"`, ErrBadArchive, 0},
		"absolute":           {fakeTar(t, [2]string{"/evil.txt", "x"}), `cat "$TAR"`, ErrBadArchive, 0},
		"case twins":         {fakeTar(t, [2]string{"A.txt", "x"}, [2]string{"a.txt", "y"}), `cat "$TAR"`, ErrBadArchive, 0},
		"file then folder":   {fakeTar(t, [2]string{"a", "x"}, [2]string{"a/b.txt", "y"}), `cat "$TAR"`, ErrBadArchive, 0},
		"bad name":           {fakeTar(t, [2]string{"what?.txt", "x"}), `cat "$TAR"`, ErrBadArchive, 0},
		"link to nothing":    {tarWith(t, &tar.Header{Name: "b.txt", Typeflag: tar.TypeLink, Linkname: "a.txt"}), `cat "$TAR"`, ErrBadArchive, 0},
		"link to skipped":    {tarWith(t, &tar.Header{Name: ".x", Typeflag: tar.TypeReg}, &tar.Header{Name: "b.txt", Typeflag: tar.TypeLink, Linkname: ".x"}), `cat "$TAR"`, ErrBadArchive, 0},
		"skipped link":       {tarWith(t, &tar.Header{Name: "a.txt", Typeflag: tar.TypeReg}, &tar.Header{Name: "__MACOSX/b", Typeflag: tar.TypeLink, Linkname: "zzz"}), `cat "$TAR"`, "", 0},
		"files before dirs":  {fakeTar(t, [2]string{"G/sub/a.exe", "MZ"}, [2]string{"G/sub/", ""}, [2]string{"G/", ""}), `cat "$TAR"`, "", 0},
		"refused mid-stream": {fakeTar(t, [2]string{"ok.txt", "x"}, [2]string{"what?.txt", "y"}), `cat "$TAR"; exec sleep 30`, ErrBadArchive, 0},
		// The re-exec's sandbox could not be set up (no Landlock).
		"no sandbox": {good, `exit 125`, ErrUnpackFailed, 0},
		// Killed by the time limit mid-stream, the torn stream is the
		// limit's, not the archive's.
		"time limit": {fakeTar(t, [2]string{"big.bin", strings.Repeat("x", 8000)}), `head -c 2000 "$TAR"; exec sleep 30`, ErrUnpackFailed, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			fakeBsdtar(t, tc.stream, tc.script)
			if tc.limit > 0 {
				old := unpackTime
				unpackTime = func(int64) time.Duration { return tc.limit }
				t.Cleanup(func() { unpackTime = old })
			}
			b := newCLIBox(t)
			root := b.archiveApp(SourceArchive, "a.7z", a7z())
			start := time.Now()
			code, out, errs := b.unpack(root, "a.7z")
			if time.Since(start) > 10*time.Second {
				t.Errorf("took %v: bsdtar was not stopped", time.Since(start))
			}
			if tc.code == "" {
				if code != 0 {
					t.Fatalf("exit %d, %q, %q", code, out, errs)
				}
				return
			}
			wantRefused(t, root, "a.7z", tc.code, code, out, errs)
			for _, p := range []string{filepath.Join(root, "evil.txt"), filepath.Join(b.root, "evil.txt")} {
				if _, err := os.Lstat(p); err == nil {
					t.Errorf("%s was written", p)
				}
			}
		})
	}
}

func tarWith(t *testing.T, hs ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, h := range hs {
		h.ModTime = zipTime
		cliMust(t, w.WriteHeader(h))
	}
	cliMust(t, w.Close())
	return buf.Bytes()
}

// A hardlink becomes a copy that counts as bytes written; a time in the
// future is now.
func TestBsdtarHardlinkAndTimes(t *testing.T) {
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	future := time.Now().Add(48 * time.Hour)
	cliMust(t, w.WriteHeader(&tar.Header{Name: "./Data/A.CAB", Typeflag: tar.TypeReg, Size: 3, Mode: 0o555, ModTime: future}))
	w.Write([]byte("cab"))
	cliMust(t, w.WriteHeader(&tar.Header{Name: "./Data/B.CAB", Typeflag: tar.TypeLink, Linkname: "./data/a.cab", ModTime: zipTime}))
	cliMust(t, w.Close())
	fakeBsdtar(t, buf.Bytes(), `cat "$TAR"`)
	b := newCLIBox(t)
	root := b.archiveApp(SourceArchive, "Disc.iso", udfSectors("CD001"))
	code, out, errs := b.unpack(root, "Disc.iso")
	if code != 0 || out != `{"bytes":6}`+"\n" {
		t.Fatalf("exit %d, %q, %q", code, out, errs)
	}
	dir := filepath.Join(root, "files", "Disc", "Data")
	for _, n := range []string{"A.CAB", "B.CAB"} {
		fi, err := os.Lstat(filepath.Join(dir, n))
		if err != nil || fi.Size() != 3 || fi.Mode() != 0o644 || fi.ModTime().After(time.Now()) {
			t.Errorf("%s: %v %v", n, fi, err)
		}
	}
}

// The re-exec reads nothing but its archive: mtree text naming another
// file is refused by Landlock (Linux with Landlock only).
func TestBsdtarSandbox(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getuid() == 0 {
		t.Skip("the sandbox is Linux's, as vapor")
	}
	if landlockABI() == 0 {
		t.Skip("no Landlock")
	}
	needBsdtar(t)
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.txt")
	cliMust(t, os.WriteFile(secret, []byte("password"), 0o644))
	mtree := filepath.Join(dir, "evil")
	cliMust(t, os.WriteFile(mtree, []byte("#mtree\n./x type=file contents="+secret+"\n"), 0o644))
	f, err := os.Open(mtree)
	cliMust(t, err)
	defer f.Close()
	cmd := bsdtarCommand(context.Background(), f, false)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil && stderr.Len() == 0 || bytes.Contains(out, []byte("password")) {
		t.Fatalf("the sandboxed bsdtar read %s: %v, %q", secret, err, stderr.String())
	}
	// Its own archive it reads.
	good := makeArchive(t, bsdtarPath, "7zip", map[string]string{"a.txt": "fine"})
	p := filepath.Join(dir, "good.7z")
	cliMust(t, os.WriteFile(p, good, 0o644))
	g, err := os.Open(p)
	cliMust(t, err)
	defer g.Close()
	cmd = bsdtarCommand(context.Background(), g, false)
	stderr.Reset()
	cmd.Stderr = &stderr
	out, err = cmd.Output()
	if err != nil || stderr.Len() > 0 || !bytes.Contains(out, []byte("fine")) {
		t.Fatalf("the sandboxed bsdtar on its own archive: %v, %q", err, stderr.String())
	}
}

func TestUnpackLimit(t *testing.T) {
	for size, want := range map[int64]time.Duration{
		0: 30 * time.Minute, 1: 31 * time.Minute, 1e9: 31 * time.Minute, 1e9 + 1: 32 * time.Minute,
		60e9: 90 * time.Minute, 1 << 50: 12 * time.Hour,
	} {
		if got := unpackLimit(size); got != want {
			t.Errorf("unpackLimit(%d) = %v, want %v", size, got, want)
		}
	}
}

// libarchive's own archives (testdata/archives): RAR 4 and 5 unpack
// through the archive path with nothing on bsdtar's stderr; a symlink,
// encrypted data and an encrypted header are bad-archive.
func TestUnpackRealFixtures(t *testing.T) {
	needBsdtar(t)
	sum := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	for _, tc := range []struct {
		file, code string
		want       map[string]string // path in files/<name>/: body, or sha256: hex
	}{
		{"test_read_format_rar_subblock.rar", "", map[string]string{"test.txt": "test text document\r\n"}},
		{"test_read_format_rar5_stored.rar", "", map[string]string{"helloworld.txt": "hello libarchive test suite!\n"}},
		{"test_read_format_rar5_compressed.rar", "", map[string]string{
			"test.bin": "sha256:588870a2dade35c2650fbb7898c9a9c7f21fce7c281198604e8d0c9737f2c375"}},
		{"test_read_format_rar.rar", ErrBadArchive, nil}, // holds a symlink
		{"test_read_format_rar_encryption_data.rar", ErrBadArchive, nil},
		{"test_read_format_7zip_encryption.7z", ErrBadArchive, nil},
		{"test_read_format_7zip_encryption_header.7z", ErrBadArchive, nil},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "archives", tc.file))
			cliMust(t, err)
			b := newCLIBox(t)
			root := b.archiveApp(SourceArchive, tc.file, data)
			code, out, errs := b.unpack(root, tc.file)
			if tc.code != "" {
				wantRefused(t, root, tc.file, tc.code, code, out, errs)
				return
			}
			if code != 0 || !strings.HasPrefix(out, `{"bytes":`) {
				t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
			}
			dir := filepath.Join(root, "files", strings.TrimSuffix(tc.file, filepath.Ext(tc.file)))
			for rel, want := range tc.want {
				got, err := os.ReadFile(filepath.Join(dir, rel))
				if h, ok := strings.CutPrefix(want, "sha256:"); ok {
					if err != nil || sum(got) != h {
						t.Errorf("%s: %d bytes, %v", rel, len(got), err)
					}
				} else if err != nil || string(got) != want {
					t.Errorf("%s: %q, %v", rel, got, err)
				}
			}
			names, _ := os.ReadDir(filepath.Join(root, "files"))
			if len(names) != 1 {
				t.Errorf("files/ holds %v, want only the unpacked folder", names)
			}
		})
	}
}

// A drive that fills up while bsdtar's stream is written is no-space.
func TestBsdtarNoSpace(t *testing.T) {
	fakeBsdtar(t, fakeTar(t, [2]string{"big.bin", strings.Repeat("x", 4096)}), `cat "$TAR"`)
	old := spaceEvery
	t.Cleanup(func() { spaceEvery, unpackFree = old, freeAt })
	spaceEvery, unpackFree = 1, func(int) int64 { return Reserve(true) - 1 }
	b := newCLIBox(t)
	root := b.archiveApp(SourceArchive, "a.7z", a7z())
	code, out, errs := b.unpack(root, "a.7z")
	wantRefused(t, root, "a.7z", ErrNoSpace, code, out, errs)
}

// Without bsdtar's read position (off Linux, or its fdinfo away), the
// progress lines are the bytes written with total 0.
func TestBsdtarProgressWithoutPosition(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("Linux reads bsdtar's position")
	}
	fakeBsdtar(t, fakeTar(t, [2]string{"a.bin", "abc"}), `cat "$TAR"; sleep 0.2`)
	old := progressEvery
	t.Cleanup(func() { progressEvery = old })
	progressEvery = 0
	b := newCLIBox(t)
	root := b.archiveApp(SourceArchive, "a.7z", a7z())
	code, out, errs := b.unpack(root, "a.7z")
	if code != 0 || !strings.Contains(errs, `,"total":0}`) {
		t.Fatalf("exit %d, %q, stderr %q", code, out, errs)
	}
}
