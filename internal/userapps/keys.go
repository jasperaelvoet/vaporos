package userapps

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"path"
	"strconv"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
	"github.com/jasperaelvoet/vaporos/internal/storage/steam"
)

// Owner is the Steam shortcut owner of every app (extensions'
// BuiltinAppsOwner).
const Owner = "apps"

const (
	steamRel        = ".local/share/Steam"
	maxPrepareState = 1 << 20
	maxShortcutsVDF = 4 << 20
	maxAccounts     = 256
)

// ErrNoKey means every key the app may have is taken.
var ErrNoKey = errors.New("no free shortcut key")

// NewID is a fresh app id, none that r's apps, retired keys or
// leftovers name. rnd is crypto/rand.Reader but in tests.
func NewID(r *Record, rnd io.Reader) (string, error) {
	if rnd == nil {
		rnd = rand.Reader
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	for range 64 {
		var b [10]byte
		if _, err := io.ReadFull(rnd, b[:]); err != nil {
			return "", err
		}
		id := make([]byte, 0, 11)
		id = append(id, 'a')
		for _, c := range b {
			id = append(id, alphabet[c&31])
		}
		if s := string(id); !r.names(s) {
			return s, nil
		}
	}
	return "", errors.New("no free app id")
}

// names reports whether id is already an app's, a leftover's or a
// retired key's.
func (r *Record) names(id string) bool {
	for _, a := range r.Apps {
		if a.ID == id {
			return true
		}
	}
	for _, l := range r.Leftovers {
		if l.ID == id {
			return true
		}
	}
	for _, ref := range r.Retired {
		if key, ok := cutRef(ref); ok && keyID(key) == id {
			return true
		}
	}
	return false
}

// AppID is the app id VaporOS gives the shortcut apps/<key>.
func AppID(key string) uint32 { return steam.ShortcutAppID(Owner, key) }

// ChooseKey is the key the app id gets next: id itself, else <id>-<n>
// with the lowest n from 1 to 999 that no app has, that is not retired
// and whose app id is none in taken (SteamAppIDs) nor another app's.
// The caller retires the app's old key first.
func ChooseKey(r *Record, id string, taken map[uint32]bool) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("bad app id %q", id)
	}
	used := map[string]bool{}
	ids := map[uint32]bool{}
	for _, a := range r.Apps {
		used[a.Key] = true
		if a.ID != id {
			ids[AppID(a.Key)] = true
		}
	}
	for _, ref := range r.Retired {
		if key, ok := cutRef(ref); ok {
			used[key] = true
		}
	}
	for n := 0; n <= MaxKeyN; n++ {
		key := id
		if n > 0 {
			key += "-" + strconv.Itoa(n)
		}
		if used[key] {
			continue
		}
		if appid := AppID(key); taken[appid] || ids[appid] {
			continue
		}
		return key, nil
	}
	return "", ErrNoKey
}

// SteamAppIDs is every shortcut app id prepare's record holds and every
// account's shortcuts.vdf has, read through gamerfs. A file that cannot
// be read is logged and left out: a collision costs a tile, not data.
func SteamAppIDs() map[uint32]bool {
	out := map[uint32]bool{}
	if b, err := gamerfs.ReadFile(config.GamerHome, config.ExtGamerStateFile, maxPrepareState); err == nil {
		var st struct {
			Shortcuts map[string]map[string]struct {
				AppID int64 `json:"appid"`
			} `json:"shortcuts"`
		}
		if err := json.Unmarshal(b, &st); err != nil {
			log.Printf("userapps: Steam's prepare record: %v", err)
		}
		for _, refs := range st.Shortcuts {
			for _, s := range refs {
				if s.AppID != 0 {
					out[uint32(s.AppID)] = true
				}
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		log.Printf("userapps: Steam's prepare record: %v", err)
	}
	userdata := path.Join(steamRel, "userdata")
	accts, err := gamerfs.ReadDirNames(config.GamerHome, userdata, maxAccounts)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("userapps: Steam's accounts: %v", err)
		}
		return out
	}
	for _, acct := range accts {
		if _, err := strconv.ParseUint(acct, 10, 32); err != nil {
			continue
		}
		rel := path.Join(userdata, acct, "config", "shortcuts.vdf")
		b, err := gamerfs.ReadFile(config.GamerHome, rel, maxShortcutsVDF)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var list []steam.Shortcut
		if err == nil {
			list, err = steam.ParseShortcuts(b)
		}
		if err != nil {
			log.Printf("userapps: %s: %v", rel, err)
			continue
		}
		for _, s := range list {
			out[s.AppID] = true
		}
	}
	return out
}
