package userapps

import (
	"testing"

	"github.com/jasperaelvoet/vaporos/internal/config"
	"github.com/jasperaelvoet/vaporos/internal/extensions"
)

func TestHelperRegistered(t *testing.T) {
	if Owner != extensions.BuiltinAppsOwner {
		t.Fatalf("Owner %q is not the built-in owner %q", Owner, extensions.BuiltinAppsOwner)
	}
	if _, ok := extensions.HelperFor(extensions.BuiltinAppsOwner).(helper); !ok {
		t.Fatal("the apps helper is not registered")
	}
}

// The sentences of docs/CONTRACTS.md "Apps", Launch hook, for an app, and
// without one to name.
func TestMessageText(t *testing.T) {
	b := newHookBox(t)
	setup, folder := b.app(setupID), b.app(folderID)
	for _, c := range []struct{ code, key, want, plain string }{
		{CodeAppRemoved, setup.Key,
			"This app isn't in VaporOS any more. Its tile goes once Steam restarts.",
			"This app isn't in VaporOS any more. Its tile goes once Steam restarts."},
		{CodeNotReady, setup.Key,
			"Heroes is still uploading. Finish its upload in VaporOS first.",
			"The app is still uploading. Finish its upload in VaporOS first."},
		{CodeUnpacking, folder.Key,
			"VaporOS is still unpacking Portable Game. Start it again in a moment.",
			"VaporOS is still unpacking the app. Start it again in a moment."},
		{CodeAppFailed, folder.Key,
			"Portable Game couldn't be set up. Check it in Apps in VaporOS.",
			"The app couldn't be set up. Check it in Apps in VaporOS."},
		{CodeNotConnected, folder.Key,
			"SATA1TB isn't connected. Connect it and start Portable Game again.",
			"Its drive isn't connected. Connect it and start the app again."},
		{CodeFilesMissing, setup.Key,
			"Heroes's files are missing from the system drive. Remove Heroes in VaporOS and add it again.",
			"The app's files are missing from its drive. Remove the app in VaporOS and add it again."},
		{CodeNoProton, setup.Key,
			"Heroes needs CachyOS Proton. Check Extensions in VaporOS, and Heroes's compatibility setting in Steam.",
			"The app needs CachyOS Proton. Check Extensions in VaporOS, and the app's compatibility setting in Steam."},
		{CodeChooseProgram, folder.Key,
			"Choose what Portable Game starts in VaporOS, then start it again.",
			"Choose what the app starts in VaporOS, then start it again."},
		{CodeProgramMissing, folder.Key,
			"The program Portable Game starts is gone. Choose another one in VaporOS.",
			"The program the app starts is gone. Choose another one in VaporOS."},
		{CodeCantWrite, folder.Key,
			"VaporOS couldn't write to Portable Game's folder on SATA1TB. Check that it has space, then try again.",
			"VaporOS couldn't write to the app's folder on its drive. Check that it has space, then try again."},
		{CodeSettingUp, setup.Key,
			"VaporOS is looking at what Heroes installed. Start it again in a moment.",
			"VaporOS is looking at what the app installed. Start it again in a moment."},
		{CodeDamaged, setup.Key,
			"Heroes's installer files are damaged. Check it in Apps in VaporOS.",
			"The app's installer files are damaged. Check it in Apps in VaporOS."},
		{CodeVerifying, setup.Key,
			"VaporOS is checking Heroes's files. Start it again in a moment.",
			"VaporOS is checking the app's files. Start it again in a moment."},
	} {
		if got, ok := (helper{}).MessageTextFor(c.code, c.key); !ok || got != c.want {
			t.Errorf("%s for %s: %q, %v\nwant %q", c.code, c.key, got, ok, c.want)
		}
		if got, ok := (helper{}).MessageText(c.code); !ok || got != c.plain {
			t.Errorf("%s: %q, %v\nwant %q", c.code, got, ok, c.plain)
		}
	}

	// A split app's installer is on its own drive.
	setup.FilesDisk, setup.FilesUUID = b.app(msiID).Disk, testUUID
	b.save()
	for _, c := range []struct{ code, want, plain string }{
		{CodeInstallerNotConnected,
			"SATA1TB, which holds Heroes's installer, isn't connected. Connect it and start Heroes again.",
			"Its drive, which holds the app's installer, isn't connected. Connect it and start the app again."},
		{CodeInstallerMissing,
			"Heroes's installer is missing from SATA1TB. Remove Heroes in VaporOS and add it again.",
			"The app's installer is missing from its drive. Remove the app in VaporOS and add it again."},
		{CodeNoSpace,
			"The system drive is almost full. Free some space, then start Heroes again.",
			"Its drive is almost full. Free some space, then start the app again."},
	} {
		if got, ok := (helper{}).MessageTextFor(c.code, setup.Key); !ok || got != c.want {
			t.Errorf("%s: %q, %v\nwant %q", c.code, got, ok, c.want)
		}
		if got, ok := (helper{}).MessageText(c.code); !ok || got != c.plain {
			t.Errorf("%s: %q, %v\nwant %q", c.code, got, ok, c.plain)
		}
	}

	// The dispatcher's hook-failed is worded by key only: it is never one
	// of the hook's own codes.
	if got, ok := (helper{}).MessageTextFor("hook-failed", setup.Key); !ok || got != "Heroes couldn't start. Try again, or check it in Apps in VaporOS." {
		t.Errorf("hook-failed: %q, %v", got, ok)
	}
	if _, ok := (helper{}).MessageText("hook-failed"); ok {
		t.Error("hook-failed counts as a code of the hook's")
	}
	for _, code := range []string{"not-mounted", "nothing-armed", ""} {
		if _, ok := (helper{}).MessageTextFor(code, setup.Key); ok {
			t.Errorf("%q has words", code)
		}
		if _, ok := (helper{}).MessageText(code); ok {
			t.Errorf("%q has plain words", code)
		}
	}

	// Once no app has the key, whatever went wrong, the app is gone.
	removed := "This app isn't in VaporOS any more. Its tile goes once Steam restarts."
	for _, key := range []string{"ax2cd3ef4gh", retiredKey} {
		for _, code := range []string{CodeNotReady, "hook-failed"} {
			if got, ok := (helper{}).MessageTextFor(code, key); !ok || got != removed {
				t.Errorf("%s for %s: %q, %v", code, key, got, ok)
			}
		}
	}

	// An apps.json vosd cannot read names no app.
	hookWrite(t, config.AppsFile(), "{")
	if got, ok := (helper{}).MessageTextFor(CodeNotReady, setup.Key); !ok || got != "The app is still uploading. Finish its upload in VaporOS first." {
		t.Errorf("unreadable: %q, %v", got, ok)
	}
}
