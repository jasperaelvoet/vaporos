package extensions

import (
	"log"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/jasperaelvoet/vaporos/internal/manifest"
)

// BuiltinAppsOwner is the Steam shortcut owner built into vos for Apps
// (internal/userapps; docs/CONTRACTS.md "Apps"): no extension, nothing to
// mount. Its helper registers under this id like an extension's, and the
// manifest reserves the word so no extension can take it.
const BuiltinAppsOwner = "apps"

// ValidShortcutOwner reports whether id may own a VaporOS shortcut: an
// extension id, or the built-in owner.
func ValidShortcutOwner(id string) bool {
	return manifest.ValidExtensionID(id) || id == BuiltinAppsOwner
}

// builtinOwner reports whether id is an owner no extension image stands
// behind, so the dispatcher runs its hook without the boot report.
func builtinOwner(id string) bool { return id == BuiltinAppsOwner }

// UserShortcuts lists the apps' shortcuts for steam.json: key, name, exe
// and start_dir of each (owner, compat_tool, art and args are steam.json's
// to set), and whether the list is the whole of them (apps.json was read;
// a missing file is an empty list). It runs under the extensions' Steam
// lock, so it must not call SyncSteam.
type UserShortcuts func() (list []SteamShortcut, complete bool)

// The provider is package-wide: SunshineApps, which the Sunshine service
// calls without the extensions service, lists the apps' tiles too.
var (
	userShortcutsMu sync.Mutex
	userShortcuts   UserShortcuts
)

// SetUserShortcuts sets what lists the apps' shortcuts (the Apps service).
// Without one no app is listed and steam.json says nothing of them being
// complete, so prepare keeps their tiles.
func (s *Service) SetUserShortcuts(f UserShortcuts) {
	userShortcutsMu.Lock()
	defer userShortcutsMu.Unlock()
	userShortcuts = f
}

// loadUserShortcuts asks the provider, false without one.
func loadUserShortcuts() ([]SteamShortcut, bool) {
	userShortcutsMu.Lock()
	f := userShortcuts
	userShortcutsMu.Unlock()
	if f == nil {
		return nil, false
	}
	return f()
}

// appShortcuts is the apps' entries in steam.json: with the default tool,
// each that prepare would take, once by key (the first), in the order Apps
// added them (apps.json's), so the bytes stay the same for the same apps
// and a new app never takes an older one's Moonlight name: Sunshine's
// apps.json numbers apps of the same name in this order. None without a
// default tool: listing them with none would hand their forced mappings
// back, and leaving them out of complete keeps them as they are.
func appShortcuts(list []SteamShortcut, defaultTool string) []SteamShortcut {
	if defaultTool == "" {
		return nil
	}
	out := []SteamShortcut{}
	seen := map[string]bool{}
	for _, sc := range list {
		if !shortcutKeyRe.MatchString(sc.Key) || seen[sc.Key] || !validShortcutName(sc.Name) ||
			!appPath(sc.Exe) || !appPath(sc.StartDir) {
			log.Printf("extensions: apps/%s: the app's shortcut %q is not one prepare takes; left out", sc.Key, sc.Name)
			continue
		}
		seen[sc.Key] = true
		out = append(out, SteamShortcut{Owner: BuiltinAppsOwner, Key: sc.Key, Name: sc.Name,
			Exe: sc.Exe, StartDir: sc.StartDir, CompatTool: defaultTool, Art: ""})
	}
	return out
}

// appPath is a path prepare takes for a shortcut: Steam keeps it in
// double quotes.
func appPath(p string) bool { return validPath(p) && len(p) <= 1024 && !strings.Contains(p, `"`) }

// validShortcutName is a name prepare writes: at most 128 bytes of UTF-8
// without control characters.
func validShortcutName(name string) bool {
	return name != "" && len(name) <= 128 && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}
