package userapps

import (
	"fmt"
	"log"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
)

// Why the launch hook refuses: the codes of its extensions.Refusal errors,
// which the dispatcher records with the shortcut's key and vosd words with
// the name and the drive of the app that has that key (docs/CONTRACTS.md
// "Apps", Launch hook).
const (
	CodeAppRemoved     = "app-removed"
	CodeNotReady       = "not-ready"
	CodeUnpacking      = "unpacking"
	CodeAppFailed      = "app-failed"
	CodeNotConnected   = gamedrive.CodeNotConnected
	CodeFilesMissing   = gamedrive.CodeFilesMissing
	CodeNoProton       = "no-proton"
	CodeChooseProgram  = "choose-program"
	CodeProgramMissing = "program-missing"
	CodeCantWrite      = "cant-write"
	CodeSettingUp      = "setting-up"
	// A split app's installer: its drive, or the installer on it.
	CodeInstallerNotConnected = "installer-not-connected"
	CodeInstallerMissing      = "installer-missing"
	CodeNoSpace               = "no-space"
	// The check of an installer's files (Checking the files).
	CodeDamaged   = "damaged"
	CodeVerifying = "verifying"
)

// codeHookFailed is the dispatcher's code for a hook's other errors: Apps
// words it by key too, so the person reads the app's name.
const codeHookFailed = "hook-failed"

// sentences are the codes' words, <name> and <drive> filled in by
// messageFor.
var sentences = map[string]string{
	CodeAppRemoved:            "This app isn't in VaporOS any more. Its tile goes once Steam restarts.",
	CodeNotReady:              "<name> is still uploading. Finish its upload in VaporOS first.",
	CodeUnpacking:             "VaporOS is still unpacking <name>. Start it again in a moment.",
	CodeAppFailed:             "<name> couldn't be set up. Check it in Apps in VaporOS.",
	CodeNotConnected:          "<drive> isn't connected. Connect it and start <name> again.",
	CodeFilesMissing:          "<name>'s files are missing from <drive>. Remove <name> in VaporOS and add it again.",
	CodeNoProton:              "<name> needs CachyOS Proton. Check Extensions in VaporOS, and <name>'s compatibility setting in Steam.",
	CodeChooseProgram:         "Choose what <name> starts in VaporOS, then start it again.",
	CodeProgramMissing:        "The program <name> starts is gone. Choose another one in VaporOS.",
	CodeCantWrite:             "VaporOS couldn't write to <name>'s folder on <drive>. Check that it has space, then try again.",
	CodeSettingUp:             "VaporOS is looking at what <name> installed. Start it again in a moment.",
	codeHookFailed:            "<name> couldn't start. Try again, or check it in Apps in VaporOS.",
	CodeInstallerNotConnected: "<drive>, which holds <name>'s installer, isn't connected. Connect it and start <name> again.",
	CodeInstallerMissing:      "<name>'s installer is missing from <drive>. Remove <name> in VaporOS and add it again.",
	CodeNoSpace:               "<drive> is almost full. Free some space, then start <name> again.",
	CodeDamaged:               "<name>'s installer files are damaged. Check it in Apps in VaporOS.",
	CodeVerifying:             "VaporOS is checking <name>'s files. Start it again in a moment.",
}

// MessageText words code without an app to name (extensions.MessageWords):
// it says which codes are the hook's own, and words a record without a key.
func (helper) MessageText(code string) (string, bool) {
	if code == codeHookFailed {
		return "", false // the dispatcher's own code, never a hook's refusal
	}
	return messageFor(code, "", "")
}

// MessageTextFor words code for the app whose shortcut key is key
// (extensions.KeyedMessageWords), reading apps.json as vosd. Once no app
// has that key, any code is app-removed; an apps.json that cannot be read
// gives the words without a name.
func (helper) MessageTextFor(code, key string) (string, bool) {
	if _, ok := sentences[code]; !ok {
		return "", false
	}
	r, err := Load(config.AppsFile())
	if err != nil {
		log.Printf("apps: wording a refused launch: %v", err)
		return messageFor(code, "", "")
	}
	a := r.ByKey(key)
	if a == nil || r.IsRetired(key) {
		return messageFor(CodeAppRemoved, "", "")
	}
	place := a.Place
	if code == CodeInstallerNotConnected || code == CodeInstallerMissing {
		place = a.FilesPlace // the installer's drive
	}
	drive := ""
	if p, err := place(); err == nil {
		drive = p.Name
	}
	return messageFor(code, a.Name, drive)
}

// messageFor is code's sentence for the app name on drive; "" names no
// app or drive, and the sentence then speaks of "the app" and "its drive".
func messageFor(code, name, drive string) (string, bool) {
	text, ok := sentences[code]
	if !ok {
		return "", false
	}
	upper := strings.HasPrefix(text, "<drive>") || (name == "" && strings.HasPrefix(text, "<name>"))
	if name == "" {
		name = "the app"
	}
	if drive == "" {
		drive = "its drive"
	}
	text = strings.NewReplacer("<name>", name, "<drive>", drive).Replace(text)
	if upper {
		text = upperFirst(text)
	}
	return text, true
}

// upperFirst upper-cases a sentence's first letter: "the system drive
// isn't connected".
func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// refusal is the hook's refusal with code; the format and args say, for
// the journal only, what was found.
func refusal(code, format string, args ...any) error {
	return extensions.Refuse(code, fmt.Errorf(format, args...))
}
