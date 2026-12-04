package userapps

import (
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf16"
)

// MaxLnk bounds the .lnk files a scan reads.
const MaxLnk = 64 << 10

// Link is what a scan takes from a Windows shortcut (MS-SHLLINK).
type Link struct {
	// LocalPath is LinkInfo's LocalBasePath with its CommonPathSuffix,
	// "" when the link has none (or says to ignore it).
	LocalPath    string
	RelativePath string // from the .lnk's folder
	WorkingDir   string
	Arguments    string
	// LocalPathANSI and StringsANSI say the local path, or the strings
	// (relative path, working folder, arguments), were in the code page:
	// a '?' there stands for a character it could not hold.
	LocalPathANSI bool
	StringsANSI   bool
}

var errLnk = errors.New("not a shell link")

// lnkCLSID is 00021401-0000-0000-C000-000000000046 as stored.
var lnkCLSID = [16]byte{0x01, 0x14, 0x02, 0x00, 0, 0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x46}

const (
	lnkHasIDList     = 1 << 0
	lnkHasLinkInfo   = 1 << 1
	lnkHasName       = 1 << 2
	lnkHasRelPath    = 1 << 3
	lnkHasWorkingDir = 1 << 4
	lnkHasArguments  = 1 << 5
	lnkHasIcon       = 1 << 6
	lnkIsUnicode     = 1 << 7
	lnkForceNoInfo   = 1 << 8

	lnkInfoLocal = 1 << 0
)

// ParseLnk reads a shell link's target, working folder and arguments.
// Everything else in it (the ID list, extra data) is skipped.
func ParseLnk(b []byte) (Link, error) {
	var l Link
	if len(b) > MaxLnk || len(b) < 0x4c || binary.LittleEndian.Uint32(b) != 0x4c || [16]byte(b[4:20]) != lnkCLSID {
		return l, errLnk
	}
	flags := binary.LittleEndian.Uint32(b[20:])
	off := 0x4c
	if flags&lnkHasIDList != 0 {
		if off+2 > len(b) {
			return l, errLnk
		}
		off += 2 + int(binary.LittleEndian.Uint16(b[off:]))
	}
	if flags&lnkHasLinkInfo != 0 {
		if off+4 > len(b) {
			return l, errLnk
		}
		size := int(binary.LittleEndian.Uint32(b[off:]))
		if size < 4 || size > len(b)-off {
			return l, errLnk
		}
		if flags&lnkForceNoInfo == 0 {
			p, ansi, err := lnkLocalPath(b[off : off+size])
			if err != nil {
				return l, err
			}
			l.LocalPath, l.LocalPathANSI = p, ansi && p != ""
		}
		off += size
	}
	strs := []struct {
		flag uint32
		to   *string
	}{
		{lnkHasName, nil},
		{lnkHasRelPath, &l.RelativePath},
		{lnkHasWorkingDir, &l.WorkingDir},
		{lnkHasArguments, &l.Arguments},
		{lnkHasIcon, nil},
	}
	l.StringsANSI = flags&lnkIsUnicode == 0
	for _, s := range strs {
		if flags&s.flag == 0 {
			continue
		}
		if off+2 > len(b) {
			return l, errLnk
		}
		n := int(binary.LittleEndian.Uint16(b[off:]))
		off += 2
		if flags&lnkIsUnicode != 0 {
			n *= 2
		}
		if n > len(b)-off {
			return l, errLnk
		}
		if s.to != nil {
			if flags&lnkIsUnicode != 0 {
				*s.to = utf16String(b[off : off+n])
			} else {
				*s.to = ansiString(b[off : off+n])
			}
			// Inno Setup writes no arguments as one NUL: a string ends
			// at its first, as it does for the shell.
			*s.to, _, _ = strings.Cut(*s.to, "\x00")
		}
		off += n
	}
	return l, nil
}

// lnkLocalPath is a LinkInfo's local path, the Unicode one when it has
// both; ansi says it is the code page's (Wine writes only that one).
func lnkLocalPath(info []byte) (p string, ansi bool, err error) {
	if len(info) < 0x1c {
		return "", false, errLnk
	}
	u32 := func(at int) int { return int(binary.LittleEndian.Uint32(info[at:])) }
	header, flags := u32(4), u32(8)
	if header < 0x1c || header > len(info) {
		return "", false, errLnk
	}
	if flags&lnkInfoLocal == 0 {
		return "", false, nil
	}
	if header >= 0x24 && len(info) >= 0x24 {
		base, ok1 := cString16(info, u32(0x1c))
		suffix, ok2 := cString16(info, u32(0x20))
		if !ok1 || !ok2 {
			return "", false, errLnk
		}
		return joinSuffix(base, suffix), false, nil
	}
	base, ok1 := cString(info, u32(0x10))
	suffix, ok2 := cString(info, u32(0x18))
	if !ok1 || !ok2 {
		return "", false, errLnk
	}
	return joinSuffix(base, suffix), true, nil
}

func joinSuffix(base, suffix string) string {
	if suffix == "" || strings.HasSuffix(base, `\`) {
		return base + suffix
	}
	return base + `\` + suffix
}

// cString is the NUL-terminated ANSI string at off.
func cString(b []byte, off int) (string, bool) {
	if off <= 0 || off >= len(b) {
		return "", false
	}
	n := 0
	for off+n < len(b) && b[off+n] != 0 {
		n++
	}
	if off+n == len(b) {
		return "", false
	}
	return ansiString(b[off : off+n]), true
}

// cString16 is the NUL-terminated UTF-16LE string at off.
func cString16(b []byte, off int) (string, bool) {
	if off <= 0 || off >= len(b) {
		return "", false
	}
	end := off
	for ; end+1 < len(b); end += 2 {
		if b[end] == 0 && b[end+1] == 0 {
			return utf16String(b[off:end]), true
		}
	}
	return "", false
}

func utf16String(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

// cp1252 is Windows-1252 from 0x80 to 0x9f; the five bytes it leaves
// undefined stay their Latin-1 runes.
var cp1252 = [32]rune{
	'€', 0x81, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0x8d, 'Ž', 0x8f,
	0x90, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0x9d, 'ž', 'Ÿ',
}

// ansiString reads a link's ANSI text as code page 1252, Wine's under the
// image's LANG=en_US.UTF-8; a character it cannot hold Wine wrote as '?'.
func ansiString(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
		if c >= 0x80 && c <= 0x9f {
			r[i] = cp1252[c-0x80]
		}
	}
	return string(r)
}

// SplitWindowsArgs splits a command line's arguments as Windows programs
// do (CommandLineToArgvW): spaces and tabs separate words outside quotes,
// 2n backslashes before a quote are n and the quote opens or closes, 2n+1
// are n and a literal quote, other backslashes are literal, and "" inside
// quotes is a literal quote.
func SplitWindowsArgs(s string) []string {
	var (
		out     []string
		word    strings.Builder
		inWord  bool
		quoted  bool
		slashes int
	)
	flush := func() {
		if inWord {
			out = append(out, word.String())
		}
		word.Reset()
		inWord = false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			slashes++
			inWord = true
			continue
		case c == '"':
			word.WriteString(strings.Repeat(`\`, slashes/2))
			inWord = true
			if slashes%2 == 1 {
				word.WriteByte('"')
			} else if quoted && i+1 < len(s) && s[i+1] == '"' {
				word.WriteByte('"')
				i++
			} else {
				quoted = !quoted
			}
			slashes = 0
			continue
		}
		word.WriteString(strings.Repeat(`\`, slashes))
		slashes = 0
		if (c == ' ' || c == '\t') && !quoted {
			flush()
			continue
		}
		word.WriteByte(c)
		inWord = true
	}
	word.WriteString(strings.Repeat(`\`, slashes))
	flush()
	if out == nil {
		out = []string{}
	}
	return out
}
