package userapps

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unicode/utf16"
)

// lnkSpec is what buildLnk writes: a shell link as Wine and Windows make
// them, built by hand from MS-SHLLINK.
type lnkSpec struct {
	local, suffix string // LinkInfo's LocalBasePath and CommonPathSuffix
	localUnicode  bool   // also the Unicode fields (LinkInfoHeaderSize 0x24)
	name, rel     string
	workdir, args string
	ansi          bool // StringData in the code page, not UTF-16
	forceNoInfo   bool
	idList        []byte
}

func buildLnk(s lnkSpec) []byte {
	var b bytes.Buffer
	le := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	var flags uint32
	if s.idList != nil {
		flags |= lnkHasIDList
	}
	if s.local != "" {
		flags |= lnkHasLinkInfo
	}
	strs := []struct {
		flag uint32
		v    string
	}{{lnkHasName, s.name}, {lnkHasRelPath, s.rel}, {lnkHasWorkingDir, s.workdir}, {lnkHasArguments, s.args}}
	for _, x := range strs {
		if x.v != "" {
			flags |= x.flag
		}
	}
	if !s.ansi {
		flags |= lnkIsUnicode
	}
	if s.forceNoInfo {
		flags |= lnkForceNoInfo
	}
	le(uint32(0x4c))
	b.Write(lnkCLSID[:])
	le(flags)
	le(uint32(0x20))          // FILE_ATTRIBUTE_ARCHIVE
	b.Write(make([]byte, 24)) // times
	le(uint32(0))             // file size
	le(uint32(0))             // icon index
	le(uint32(1))             // SW_SHOWNORMAL
	b.Write(make([]byte, 2+2+4+4))
	if s.idList != nil {
		le(uint16(len(s.idList)))
		b.Write(s.idList)
	}
	if s.local != "" {
		header := 0x1c
		if s.localUnicode {
			header = 0x24
		}
		vol := []byte{0x11, 0, 0, 0, 3, 0, 0, 0, 0x78, 0x56, 0x34, 0x12, 0x10, 0, 0, 0, 0}
		body := bytes.Buffer{}
		volOff := header
		body.Write(vol)
		baseOff := volOff + body.Len()
		body.Write(latin1(s.local + "\x00"))
		suffixOff := volOff + body.Len()
		body.Write(latin1(s.suffix + "\x00"))
		var baseU, suffixU int
		if s.localUnicode {
			baseU = volOff + body.Len()
			body.Write(utf16z(s.local))
			suffixU = volOff + body.Len()
			body.Write(utf16z(s.suffix))
		}
		le(uint32(header + body.Len()))
		le(uint32(header))
		le(uint32(lnkInfoLocal))
		le(uint32(volOff))
		le(uint32(baseOff))
		le(uint32(0))
		le(uint32(suffixOff))
		if s.localUnicode {
			le(uint32(baseU))
			le(uint32(suffixU))
		}
		b.Write(body.Bytes())
	}
	for _, x := range strs {
		if x.v == "" {
			continue
		}
		if s.ansi {
			le(uint16(len(latin1(x.v))))
			b.Write(latin1(x.v))
			continue
		}
		u := utf16.Encode([]rune(x.v))
		le(uint16(len(u)))
		le(u)
	}
	le(uint32(0)) // TerminalBlock
	return b.Bytes()
}

func latin1(s string) []byte {
	var b []byte
	for _, r := range s {
		b = append(b, byte(r))
	}
	return b
}

func utf16z(s string) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, utf16.Encode([]rune(s+"\x00")))
	return b.Bytes()
}

// lnkFixtures are the files in testdata/lnk: VOS_GEN_LNK=1 writes them,
// otherwise each must still be what buildLnk makes.
var lnkFixtures = map[string]struct {
	spec lnkSpec
	want Link
}{
	"wine-start-menu.lnk": {
		lnkSpec{local: `C:\GOG Games\HoMM 3 Complete\HEROES3.exe`, localUnicode: true, idList: []byte{0x14, 0, 0x1f, 0x50, 0xe0, 0x4f, 0xd0, 0x20, 0xea, 0x3a, 0x69, 0x10, 0xa2, 0xd8, 0x08, 0, 0x2b, 0x30, 0x30, 0x9d, 0, 0},
			name: "Heroes of Might and Magic 3", workdir: `C:\GOG Games\HoMM 3 Complete`, args: `-windowed "-lang en"`},
		Link{LocalPath: `C:\GOG Games\HoMM 3 Complete\HEROES3.exe`, WorkingDir: `C:\GOG Games\HoMM 3 Complete`, Arguments: `-windowed "-lang en"`},
	},
	"ansi-suffix.lnk": {
		lnkSpec{local: `C:\Games\`, suffix: `Café\game.exe`, ansi: true, workdir: `C:\Games\Café`},
		Link{LocalPath: `C:\Games\Café\game.exe`, WorkingDir: `C:\Games\Café`, LocalPathANSI: true, StringsANSI: true},
	},
	// Wine writes LinkInfo in the code page only: 0x99 is 1252's ™, and a
	// character 1252 cannot hold is '?'.
	"wine-ansi.lnk": {
		lnkSpec{local: "C:\\Games\\Foo\u0099\\????\\game.exe", workdir: `C:\Games`},
		Link{LocalPath: `C:\Games\Foo™\????\game.exe`, WorkingDir: `C:\Games`, LocalPathANSI: true},
	},
	// Inno Setup under Wine: no arguments is one NUL, and the working
	// folder ends in a backslash.
	"inno-no-args.lnk": {
		lnkSpec{local: `C:\Games\Some Game\Launcher.exe`, workdir: `C:\Games\Some Game\`, args: "\x00"},
		Link{LocalPath: `C:\Games\Some Game\Launcher.exe`, WorkingDir: `C:\Games\Some Game\`, LocalPathANSI: true},
	},
	"relative.lnk": {
		lnkSpec{rel: `..\..\..\..\..\..\Program Files\Tool\tool.exe`, name: "Tool"},
		Link{RelativePath: `..\..\..\..\..\..\Program Files\Tool\tool.exe`},
	},
	"z-drive.lnk": {
		lnkSpec{local: `Z:\var\home\vapor\game.exe`, forceNoInfo: true, rel: `game.exe`},
		Link{RelativePath: `game.exe`},
	},
}

func TestLnkFixtures(t *testing.T) {
	dir := filepath.Join("testdata", "lnk")
	gen := os.Getenv("VOS_GEN_LNK") == "1"
	if gen {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, fx := range lnkFixtures {
		b := buildLnk(fx.spec)
		file := filepath.Join(dir, name)
		if gen {
			if err := os.WriteFile(file, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		disk, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s: %v (VOS_GEN_LNK=1 writes it)", name, err)
		}
		if !bytes.Equal(disk, b) {
			t.Errorf("%s differs from what buildLnk makes (VOS_GEN_LNK=1 rewrites it)", name)
		}
		got, err := ParseLnk(disk)
		if err != nil || !reflect.DeepEqual(got, fx.want) {
			t.Errorf("%s: got %+v, %v; want %+v", name, got, err, fx.want)
		}
	}
}

func TestParseLnkRefuses(t *testing.T) {
	good := buildLnk(lnkFixtures["wine-start-menu.lnk"].spec)
	for i := 0; i < len(good)-4; i++ {
		// Truncated anywhere before the terminal block: an error or a
		// shorter answer, never a panic.
		ParseLnk(good[:i])
	}
	if _, err := ParseLnk(good[:0x40]); err == nil {
		t.Error("a short header parsed")
	}
	bad := bytes.Clone(good)
	bad[4] ^= 0xff
	if _, err := ParseLnk(bad); err == nil {
		t.Error("a wrong CLSID parsed")
	}
	if _, err := ParseLnk(append(bytes.Clone(good), make([]byte, MaxLnk)...)); err == nil {
		t.Error("a link over MaxLnk parsed")
	}
	// A LinkInfo whose size runs past the file.
	huge := bytes.Clone(good)
	off := 0x4c + 2 + int(binary.LittleEndian.Uint16(huge[0x4c:]))
	binary.LittleEndian.PutUint32(huge[off:], 1<<30)
	if _, err := ParseLnk(huge); err == nil {
		t.Error("a LinkInfo past the end parsed")
	}
}

func FuzzParseLnk(f *testing.F) {
	for _, fx := range lnkFixtures {
		f.Add(buildLnk(fx.spec))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		l, err := ParseLnk(b)
		if err != nil {
			return
		}
		for _, s := range []string{l.LocalPath, l.RelativePath, l.WorkingDir, l.Arguments} {
			if len(s) > 3*len(b) {
				t.Fatalf("a string of %d bytes from %d", len(s), len(b))
			}
		}
	})
}

func TestSplitWindowsArgs(t *testing.T) {
	for in, want := range map[string][]string{
		``:                         {},
		`   `:                      {},
		`-windowed`:                {"-windowed"},
		`a  b	c`:                   {"a", "b", "c"},
		`"two words" x`:            {"two words", "x"},
		`a"b c"d`:                  {"ab cd"},
		`C:\path\ x`:               {`C:\path\`, "x"},
		`"C:\path\\" x`:            {`C:\path\`, "x"},
		`a\\\"b`:                   {`a\"b`},
		`a\\\\"b c"`:               {`a\\b c`},
		`"say ""hi"""`:             {`say "hi"`},
		`""`:                       {""},
		`-lang "en us" -skipintro`: {"-lang", "en us", "-skipintro"},
	} {
		if got := SplitWindowsArgs(in); !reflect.DeepEqual(got, want) {
			t.Errorf("SplitWindowsArgs(%q) = %q, want %q", in, got, want)
		}
	}
}
