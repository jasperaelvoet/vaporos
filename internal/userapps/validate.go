package userapps

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of docs/CONTRACTS.md "Apps".
const (
	MaxNameRunes   = 60
	MaxNameBytes   = 128 // prepare refuses a shortcut name longer than this
	MaxFiles       = 4096
	MaxTotalBytes  = 1 << 40
	MaxUploadDepth = 16
	MaxEntryDepth  = 32 // a zip entry's
	MaxTargetDepth = 40 // files/, the zip's folder and an entry, with room to spare
	MaxPathBytes   = 4096
	MaxComponent   = 255
	MaxArgs        = 16
	MaxArgBytes    = 256
	MaxCandidates  = 50
	// MaxCandidateBytes is what one app's candidates may take in
	// apps.json, as JSON: a program the person installed writes them.
	MaxCandidateBytes = 64 << 10
	MaxLabelBytes     = 255
	MaxRetired        = 4096
	MaxLeftovers      = 256
	MaxKeyN           = 999
)

var (
	idRe  = regexp.MustCompile(`^a[a-z2-7]{10}$`)
	keyRe = regexp.MustCompile(`^(a[a-z2-7]{10})(?:-([1-9][0-9]{0,2}))?$`)
	// installerRe is what cmd's command line takes unquoted: no %, &, ^,
	// comma or semicolon.
	installerRe = regexp.MustCompile(`^[A-Za-z0-9 ._()+\[\]~'-]{1,128}$`)
)

// ValidID reports whether s is an app id.
func ValidID(s string) bool { return idRe.MatchString(s) }

// ValidKey reports whether s is a shortcut key an app may have: its id,
// or <id>-<n> with n 1–999.
func ValidKey(s string) bool { return keyRe.MatchString(s) }

// keyID is the id a valid key belongs to.
func keyID(key string) string {
	if m := keyRe.FindStringSubmatch(key); m != nil {
		return m[1]
	}
	return ""
}

// CleanName trims a name a person typed and checks it.
func CleanName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if err := checkName(s); err != nil {
		return "", err
	}
	return s, nil
}

func checkName(s string) error {
	switch {
	case s == "":
		return errors.New("the name is empty")
	case !utf8.ValidString(s):
		return errors.New("the name is not UTF-8")
	case utf8.RuneCountInString(s) > MaxNameRunes:
		return fmt.Errorf("the name is longer than %d characters", MaxNameRunes)
	case len(s) > MaxNameBytes:
		return fmt.Errorf("the name is longer than %d bytes", MaxNameBytes)
	case strings.ContainsFunc(s, unicode.IsControl):
		return errors.New("the name holds a control character")
	case strings.TrimSpace(s) != s:
		return errors.New("the name starts or ends with a space")
	}
	return nil
}

// validComponent is the rule for one component of any path in an app:
// what Windows can open and Wine can find, with the leading dot kept for
// VaporOS's own names.
func validComponent(c string) bool {
	if c == "" || len(c) > MaxComponent || !utf8.ValidString(c) {
		return false
	}
	if c[0] == '.' || strings.HasSuffix(c, " ") || strings.HasSuffix(c, ".") {
		return false
	}
	return !strings.ContainsFunc(c, func(r rune) bool {
		return unicode.IsControl(r) || strings.ContainsRune(`\/:*?"<>|`, r)
	})
}

// checkRel checks a relative, slash-separated path of at most depth
// components, each following validComponent.
func checkRel(p string, depth int) error {
	switch {
	case p == "":
		return errors.New("empty path")
	case len(p) > MaxPathBytes:
		return fmt.Errorf("path longer than %d bytes", MaxPathBytes)
	}
	parts := strings.Split(p, "/")
	if len(parts) > depth {
		return fmt.Errorf("%q is more than %d folders deep", p, depth)
	}
	for _, c := range parts {
		if !validComponent(c) {
			return fmt.Errorf("%q: the name %q is not allowed", p, c)
		}
	}
	return nil
}

func checkFile(p string, depth int) error {
	if err := checkRel(p, depth); err != nil {
		return err
	}
	if hasSuffixFold(p, ".vos-part") {
		return fmt.Errorf("%q ends in .vos-part", p)
	}
	return nil
}

// CheckUploadPath checks the path of an uploaded file.
func CheckUploadPath(p string) error { return checkFile(p, MaxUploadDepth) }

// CheckEntryPath checks the path of a file or folder in a zip, without a
// folder's trailing slash.
func CheckEntryPath(p string) error { return checkFile(p, MaxEntryDepth) }

// CheckInstallerPath checks the installer's path: an upload's path whose
// every component also goes unquoted onto cmd's command line, naming an
// .exe or .msi.
func CheckInstallerPath(p string) error {
	if err := CheckUploadPath(p); err != nil {
		return err
	}
	for _, c := range strings.Split(p, "/") {
		if !installerRe.MatchString(c) {
			return fmt.Errorf("the installer's path %q holds a character cmd would misread", p)
		}
	}
	if !IsInstaller(p) {
		return fmt.Errorf("%q is not an .exe or .msi", p)
	}
	return nil
}

// IsInstaller reports whether p names an .exe or .msi, case aside.
func IsInstaller(p string) bool { return hasSuffixFold(p, ".exe") || hasSuffixFold(p, ".msi") }

// IsMSI reports whether p names an .msi, case aside.
func IsMSI(p string) bool { return hasSuffixFold(p, ".msi") }

// IsExe reports whether p names an .exe, case aside.
func IsExe(p string) bool { return hasSuffixFold(p, ".exe") }

// IsZip reports whether p names a .zip, case aside.
func IsZip(p string) bool { return hasSuffixFold(p, ".zip") }

// CheckTarget checks a program the tile may start: an .exe relative to
// the root, under pfx/drive_c/ (outside Wine's own windows/) or files/.
func CheckTarget(p string) error {
	if err := checkRel(p, MaxTargetDepth); err != nil {
		return err
	}
	l := strings.ToLower(p)
	switch {
	case !IsExe(p):
		return fmt.Errorf("%q is not an .exe", p)
	case strings.HasPrefix(l, "pfx/drive_c/windows/"):
		return fmt.Errorf("%q is part of Wine", p)
	case !strings.HasPrefix(p, "pfx/drive_c/") && !strings.HasPrefix(p, "files/"):
		return fmt.Errorf("%q is not under pfx/drive_c/ or files/", p)
	}
	return nil
}

// CheckWorkdir checks the folder a program starts in, relative to the
// root; "" is the program's own folder.
func CheckWorkdir(p string) error {
	if p == "" {
		return nil
	}
	return checkRel(p, MaxTargetDepth)
}

// CheckArgs checks the words a program gets as its arguments.
func CheckArgs(args []string) error {
	if len(args) > MaxArgs {
		return fmt.Errorf("more than %d arguments", MaxArgs)
	}
	for _, a := range args {
		switch {
		case a == "" || len(a) > MaxArgBytes:
			return fmt.Errorf("an argument must be 1 to %d bytes", MaxArgBytes)
		case !utf8.ValidString(a) || strings.ContainsFunc(a, func(r rune) bool {
			return r == '"' || r == '%' || unicode.IsControl(r)
		}):
			return fmt.Errorf("the argument %q holds \", %% or a control character", a)
		}
	}
	return nil
}

// foldKey is a path as Wine looks it up: case aside.
func foldKey(p string) string { return strings.ToLower(p) }

func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
}

// CheckFiles checks a source's files and its installer: the rules for
// each path, their number and size, that no two are the same or one a
// folder of another case aside, and what the source holds.
func CheckFiles(source string, files []File, installer string) error {
	if len(files) == 0 || len(files) > MaxFiles {
		return fmt.Errorf("1 to %d files", MaxFiles)
	}
	var total int64
	seen := map[string]bool{}
	dirs := map[string]bool{}
	exes := 0
	for _, f := range files {
		if err := CheckUploadPath(f.Path); err != nil {
			return err
		}
		if f.Size < 0 || f.Size > MaxTotalBytes {
			return fmt.Errorf("%q: bad size %d", f.Path, f.Size)
		}
		if total += f.Size; total > MaxTotalBytes {
			return errors.New("the files are larger than 1 TiB in all")
		}
		k := foldKey(f.Path)
		if seen[k] || dirs[k] {
			return fmt.Errorf("%q is there twice, or is a folder too", f.Path)
		}
		seen[k] = true
		for d := path.Dir(k); d != "."; d = path.Dir(d) {
			if seen[d] {
				return fmt.Errorf("%q is in a folder that is also a file", f.Path)
			}
			dirs[d] = true
		}
		if IsExe(f.Path) {
			exes++
		}
	}
	switch source {
	case SourceInstaller:
		if !seen[foldKey(installer)] || !containsPath(files, installer) {
			return fmt.Errorf("the installer %q is none of the files", installer)
		}
		return CheckInstallerPath(installer)
	case SourceExe:
		if len(files) != 1 || exes != 1 {
			return errors.New("an .exe source is one .exe")
		}
	case SourceZip:
		if len(files) != 1 || !IsZip(files[0].Path) {
			return errors.New("a zip source is one .zip")
		}
	case SourceFolder:
		if exes == 0 {
			return errors.New("the folder holds no .exe")
		}
	default:
		return fmt.Errorf("unknown source %q", source)
	}
	if installer != "" {
		return errors.New("only an installer source names an installer")
	}
	return nil
}

func containsPath(files []File, p string) bool {
	for _, f := range files {
		if f.Path == p {
			return true
		}
	}
	return false
}

// DefaultInstaller is the installer when a request names none: the only
// .exe or .msi at the top.
func DefaultInstaller(files []File) (string, bool) {
	found := ""
	for _, f := range files {
		if !strings.Contains(f.Path, "/") && IsInstaller(f.Path) {
			if found != "" {
				return "", false
			}
			found = f.Path
		}
	}
	return found, found != ""
}
