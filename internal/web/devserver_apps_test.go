package web

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/api"
	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/userapps"
)

// The dev server's fake of Apps (internal/userapps routes.go): one
// document, base/apps.json, as GET /apps answers it, with "streaming"
// taken from the Sunshine document. It refuses what the real handlers
// refuse, in their words, with the real rules for names, files, targets
// and arguments (TestValidationParity holds it to them), and
// demo/engine.js does the same (TestFakeEnginesAgree). Every change
// publishes the document as apps.state.
//
// While the dev server runs, time moves an app on: a finished archive
// unpacks in five steps of appTick and is then scanned (an installer's
// archive is then ready to install from setup/setup.exe, its files
// unchecked: it holds no MD5 list), a finished installer with an .md5
// file among its files is checked in appVerifySteps steps of at most
// appVerifyStep bytes (and checks out), a finished
// program or folder is scanned, a tile started in the stream runs (an
// installer for appInstallRun, then the scan of what it installed finds
// one Start menu entry and the app plays; a program for appPlayRun), and
// Restart Steam while Steam runs (the gaming or streaming state) adds
// the pending tiles after appRestart. A session's start adds them too,
// as Steam's start does, without an event. New apps get the ids
// anew<n>, as base32, so vectors and flows can name them; a removed
// app's chunks answer 410 until the box restarts.

const (
	appTick        = 400 * time.Millisecond
	appInstallRun  = 2 * time.Second
	appPlayRun     = 4 * time.Second
	appRestart     = 1200 * time.Millisecond
	appUnpackStep  = 5       // steps of an unpack
	appVerifySteps = 3       // steps of a check of the files
	appFetchSteps  = 3       // steps of a ready-made setup's download
	appVerifyStep  = 2 << 30 // bytes a step checks at most, so a preset's large check can be read
	appMaxChunk    = 16 << 20
)

func (f *devFake) appsRoutes(add fakeAdder) {
	add("GET", "/apps", api.Authed, func(w http.ResponseWriter, r *http.Request) any {
		d := f.appsAnswerLocked()
		d["local"] = true // the dev server runs on this machine
		return d
	})
	add("POST", "/apps", api.Authed, f.appAdd)
	add("POST", "/apps/restart-steam", api.Authed, f.appRestartSteam)
	add("PUT", "/apps/{id}/files/{n}", api.Authed, f.appChunk)
	add("POST", "/apps/{id}/finish", api.Authed, f.appFinish)
	add("POST", "/apps/{id}/setup", api.Authed, f.appSetup)
	add("PUT", "/apps/{id}/setup/files/{n}", api.Authed, f.appSetupChunk)
	add("POST", "/apps/{id}/setup/finish", api.Authed, f.appSetupFinish)
	add("POST", "/apps/{id}/setup/fetch", api.Authed, f.appSetupFetch)
	add("DELETE", "/apps/{id}/setup", api.Authed, f.appSetupCancel)
	add("PUT", "/apps/{id}", api.Authed, f.appChange)
	add("POST", "/apps/{id}/scan", api.Authed, f.appScan)
	add("POST", "/apps/{id}/verify", api.Authed, f.appVerify)
	add("POST", "/apps/{id}/start", api.Authed, f.appStart)
	add("POST", "/apps/{id}/readd", api.Authed, f.appReadd)
	add("DELETE", "/apps/{id}", api.Authed, f.appRemove)
}

// appsAnswerLocked is the document as GET /apps and apps.state send it.
func (f *devFake) appsAnswerLocked() map[string]any {
	d := cloneDoc(f.doc("apps"))
	d["streaming"] = f.doc("sunshine")["streaming"] == true
	return d
}

func (f *devFake) appsChangedLocked() {
	f.emitLocked("apps.state", f.appsAnswerLocked())
}

func (f *devFake) appLocked(id string) map[string]any {
	for _, x := range asList(f.doc("apps")["apps"]) {
		if m := asObj(x); asStr(m["id"]) == id {
			return m
		}
	}
	return nil
}

func (f *devFake) placeLocked(disk string) map[string]any {
	for _, p := range asList(f.doc("apps")["places"]) {
		if m := asObj(p); asStr(m["disk"]) == disk {
			return m
		}
	}
	return nil
}

// appRefuse is a refusal the real handlers answer as {"reason"}.
func appRefuse(code int, reason string) any {
	return fakeStatus{code, map[string]string{"reason": reason}}
}

func appMissing(w http.ResponseWriter) any { return refused(w, http.StatusNotFound, "no such app") }

// appGameRunning is a Steam game running: here, an app's tile.
func (f *devFake) appGameRunningLocked() bool {
	for _, x := range asList(f.doc("apps")["apps"]) {
		if asObj(x)["running"] == true {
			return true
		}
	}
	return false
}

// appBusy is a job of the app running (the real op lock).
func appBusy(x map[string]any) bool { return x["job"] != nil }

const appIDAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// appFakeID is the n-th id the fake gives: "anew" and n in base32.
func appFakeID(n int) string {
	b := []byte("aaaaaaa")
	for i := len(b) - 1; i >= 0 && n > 0; i-- {
		b[i] = appIDAlphabet[n%32]
		n /= 32
	}
	return "anew" + string(b)
}

// appGameID is the game id prepare records for apps/<key> when Steam
// keeps VaporOS's app id.
func appGameID(key string) string {
	appid := crc32.ChecksumIEEE([]byte("apps/"+key)) | 0x80000000
	return strconv.FormatUint(uint64(appid)<<32|0x02000000, 10)
}

func (f *devFake) appAdd(w http.ResponseWriter, r *http.Request) any {
	var req userapps.AddRequest
	if !strictBody(w, r, &req) {
		return nil
	}
	name, err := userapps.CleanName(req.Name)
	if err != nil {
		return refused(w, http.StatusBadRequest, err.Error())
	}
	files := slices.Clone(req.Files)
	inst := req.Installer
	installers := []string{}
	if req.Source == userapps.SourceInstaller {
		installers = userapps.RankInstallers(req.Source, files)
		switch {
		case inst != "" && !slices.Contains(installers, inst):
			if err := userapps.CheckFiles(req.Source, files, inst); err != nil {
				return refused(w, http.StatusBadRequest, err.Error())
			}
			return refused(w, http.StatusBadRequest, fmt.Sprintf("%q is not an installer VaporOS can run", inst))
		case len(installers) == 0:
			return refused(w, http.StatusBadRequest, "no installer: none of the files is an .exe or .msi VaporOS can run")
		case inst == "":
			inst = installers[0]
		}
	}
	if err := userapps.CheckFiles(req.Source, files, inst); err != nil {
		return refused(w, http.StatusBadRequest, err.Error())
	}
	disk := gamedrive.Normalize(req.Disk)
	place := f.placeLocked(disk)
	if disk == "" || place == nil {
		return refused(w, http.StatusBadRequest, fmt.Sprintf("%q is no drive apps can go on", req.Disk))
	}
	filesDisk, filesPlace := disk, place
	if req.FilesDisk != "" {
		filesDisk = gamedrive.Normalize(req.FilesDisk)
		if filesDisk != disk && !userapps.Installs(req.Source) {
			return refused(w, http.StatusBadRequest, "only an installer's files may be kept on another drive")
		}
		if filesPlace = f.placeLocked(filesDisk); filesDisk == "" || filesPlace == nil {
			return refused(w, http.StatusBadRequest, fmt.Sprintf("%q is no drive apps can go on", req.FilesDisk))
		}
	}
	doc := f.doc("apps")
	var total float64
	for _, fl := range files {
		total += float64(fl.Size)
	}
	need := total
	if userapps.Unpacks(req.Source) {
		need = 2 * total
	}
	receiving, lack := f.appUploadsLocked(filesDisk)
	switch {
	case float64(receiving) >= math.Max(asNum(asObj(doc["limits"])["receiving"]), 1):
		return appRefuse(http.StatusConflict, "too-many")
	case doc["proton"] != true:
		return appRefuse(http.StatusConflict, "no-proton")
	case place["ok"] != true:
		return fakeStatus{http.StatusConflict, map[string]any{"reason": "drive", "disk": disk}}
	case filesPlace["ok"] != true:
		return fakeStatus{http.StatusConflict, map[string]any{"reason": "drive", "disk": filesDisk}}
	}
	if need, free := need+lack, asNum(filesPlace["free"]); need > free {
		return fakeStatus{http.StatusInsufficientStorage, map[string]any{"code": userapps.ErrNoSpace, "need": need, "free": free, "disk": filesDisk}}
	}
	id := ""
	for n := 1; id == "" || f.appLocked(id) != nil || f.appsGone[id]; n++ {
		id = appFakeID(n)
	}
	phase := userapps.PhasePlay
	if userapps.Installs(req.Source) {
		phase = userapps.PhaseInstall
	}
	list := []any{}
	for _, fl := range files {
		list = append(list, map[string]any{"path": fl.Path, "size": float64(fl.Size), "received": 0.0})
	}
	x := map[string]any{
		"id": id, "key": id, "name": name, "kind": userapps.KindWindows, "source": req.Source, "disk": disk,
		"drive":      map[string]any{"label": asStr(place["label"]), "connected": true},
		"files_disk": filesDisk, "files_drive": map[string]any{"label": asStr(filesPlace["label"]), "connected": true},
		"state": userapps.StateReceiving, "phase": phase, "error": "", "files": list, "bytes": total, "received": 0.0,
		"installer": inst, "installers": stringsAny(installers), "checked": "", "damaged": []any{},
		"target": "", "workdir": "", "args": []any{},
		"candidates": []any{}, "used": 0.0,
		"steam": map[string]any{"status": userapps.SteamPending}, "running": false, "job": nil, "adding": nil, "ready": []any{},
	}
	doc["apps"] = append(asList(doc["apps"]), x)
	filesPlace["free"] = math.Max(asNum(filesPlace["free"])-total, 0)
	f.appsChangedLocked()
	return fakeStatus{http.StatusCreated, x}
}

// appUploadsLocked counts the uploads under way, apps receiving and
// setups being added alike, and what those on disk still lack.
func (f *devFake) appUploadsLocked(disk string) (n int, lack float64) {
	for _, x := range asList(f.doc("apps")["apps"]) {
		m := asObj(x)
		ad := asObj(m["adding"])
		if m["state"] != userapps.StateReceiving && m["adding"] == nil {
			continue
		}
		n++
		if appFilesDisk(m) != disk {
			continue
		}
		if m["state"] == userapps.StateReceiving {
			lack += math.Max(asNum(m["bytes"])-asNum(m["received"]), 0)
		}
		if m["adding"] != nil {
			lack += math.Max(asNum(ad["bytes"])-asNum(ad["received"]), 0)
		}
	}
	return n, lack
}

// appSetup is POST /apps/{id}/setup: a setup added to an installed app
// (userapps.AddSetup), in the lowest added-<n> none of its installers is
// in.
func (f *devFake) appSetup(w http.ResponseWriter, r *http.Request) any {
	var req userapps.SetupRequest
	if !strictBody(w, r, &req) {
		return nil
	}
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case !appInstalls(x):
		return refused(w, http.StatusBadRequest, asStr(x["name"])+" has no installer: only an app that installs takes a setup")
	case x["state"] != userapps.StateReady:
		return appRefuse(http.StatusConflict, "not-ready")
	case x["adding"] != nil:
		return appRefuse(http.StatusConflict, "adding")
	}
	// A ready-made setup (userapps' list, as the document has it): its one
	// file, which the fake downloads in steps.
	if req.Ready != "" {
		var rd map[string]any
		for _, v := range asList(f.doc("apps")["ready"]) {
			if m := asObj(v); asStr(m["id"]) == req.Ready {
				rd = m
			}
		}
		switch {
		case len(req.Files) > 0 || req.Installer != "":
			return refused(w, http.StatusBadRequest, "a ready-made setup comes with no files")
		case rd == nil:
			return refused(w, http.StatusBadRequest, fmt.Sprintf("%q is no ready-made setup", req.Ready))
		}
		req.Files, req.Installer = []userapps.File{{Path: asStr(rd["file"]), Size: int64(asNum(rd["size"]))}}, asStr(rd["file"])
	}
	if _, _, err := userapps.SetupIn(req, userapps.AddedName(userapps.MaxAdded)); err != nil {
		return refused(w, http.StatusBadRequest, err.Error())
	}
	filesDisk := appFilesDisk(x)
	place := f.placeLocked(filesDisk)
	doc := f.doc("apps")
	receiving, lack := f.appUploadsLocked(filesDisk)
	switch {
	case appBusy(x):
		return appRefuse(http.StatusConflict, "busy")
	case asObj(appFilesDrive(x))["connected"] != true || place == nil:
		return appRefuse(http.StatusConflict, userapps.CodeNotConnected)
	case float64(receiving) >= math.Max(asNum(asObj(doc["limits"])["receiving"]), 1):
		return appRefuse(http.StatusConflict, "too-many")
	}
	top := ""
	for n := 1; top == ""; n++ {
		top = userapps.AddedName(n)
		for _, p := range asList(x["installers"]) {
			if strings.HasPrefix(asStr(p), top+"/") {
				top = ""
				break
			}
		}
	}
	files, inst, _ := userapps.SetupIn(req, top)
	var total float64
	list := []any{}
	for _, fl := range files {
		total += float64(fl.Size)
		list = append(list, map[string]any{"path": fl.Path, "size": float64(fl.Size), "received": 0.0})
	}
	if need, free := total+lack, asNum(place["free"]); need > free {
		return fakeStatus{http.StatusInsufficientStorage, map[string]any{"code": userapps.ErrNoSpace, "need": need, "free": free, "disk": filesDisk}}
	}
	x["adding"] = map[string]any{"folder": top, "files": list, "bytes": total, "received": 0.0, "installer": inst, "ready": req.Ready, "error": ""}
	place["free"] = math.Max(asNum(place["free"])-total, 0)
	if req.Ready != "" {
		x["job"] = map[string]any{"kind": "fetch", "bytes": 0.0, "total": total}
		f.appLaterLocked("fetch", asStr(x["id"]), appTick)
	}
	f.appsChangedLocked()
	return fakeStatus{http.StatusCreated, x}
}

// appSetupFetch is POST /apps/{id}/setup/fetch: a ready-made setup's
// download, tried again from what it has.
func (f *devFake) appSetupFetch(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	ad := map[string]any{}
	if x != nil {
		ad = asObj(x["adding"])
	}
	switch {
	case x == nil:
		return appMissing(w)
	case asStr(ad["ready"]) == "":
		return appRefuse(http.StatusConflict, "no-setup")
	case appBusy(x):
		return appRefuse(http.StatusConflict, "busy")
	}
	ad["error"] = ""
	x["job"] = map[string]any{"kind": "fetch", "bytes": asNum(ad["received"]), "total": asNum(ad["bytes"])}
	f.appLaterLocked("fetch", asStr(x["id"]), appTick)
	f.appsChangedLocked()
	return x
}

// appSetupDone adds the setup being added to x, every file of which is
// there (userapps.FinishSetup).
func appSetupDone(x map[string]any) {
	ad := asObj(x["adding"])
	var files []userapps.File
	for _, fl := range asList(ad["files"]) {
		m := asObj(fl)
		files = append(files, userapps.File{Path: asStr(m["path"]), Size: int64(asNum(m["size"]))})
	}
	inst := asStr(ad["installer"])
	list := append(asList(x["installers"]), inst)
	for _, p := range userapps.RankInstallers(userapps.SourceInstaller, files) {
		if p != inst {
			list = append(list, p)
		}
	}
	x["installers"], x["installer"], x["adding"] = list, inst, nil
	if id := asStr(ad["ready"]); id != "" {
		x["ready"] = append(asList(x["ready"]), map[string]any{"installer": inst, "id": id})
	}
	x["phase"], x["error"] = userapps.PhaseInstall, ""
	x["used"] = asNum(x["used"]) + asNum(ad["bytes"])
}

func (f *devFake) appSetupFinish(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case x["adding"] == nil || asStr(asObj(x["adding"])["ready"]) != "":
		return x
	case appBusy(x):
		return appRefuse(http.StatusConflict, "busy")
	}
	for _, fl := range asList(asObj(x["adding"])["files"]) {
		if m := asObj(fl); asNum(m["received"]) < asNum(m["size"]) {
			return appRefuse(http.StatusConflict, "incomplete")
		}
	}
	appSetupDone(x)
	f.appsChangedLocked()
	return x
}

func (f *devFake) appSetupCancel(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case x["adding"] == nil:
		return appRefuse(http.StatusConflict, "no-setup")
	case appBusy(x) && asObj(x["job"])["kind"] != "fetch": // a cancel stops its download
		return appRefuse(http.StatusConflict, "busy")
	}
	if place := f.placeLocked(appFilesDisk(x)); place != nil {
		place["free"] = asNum(place["free"]) + asNum(asObj(x["adding"])["bytes"])
	}
	x["adding"], x["job"] = nil, nil
	f.appsChangedLocked()
	return x
}

func (f *devFake) appChunk(w http.ResponseWriter, r *http.Request) any {
	return f.appChunkOf(w, r, false)
}

func (f *devFake) appSetupChunk(w http.ResponseWriter, r *http.Request) any {
	return f.appChunkOf(w, r, true)
}

// appChunkOf is a chunk of an app's own file, or of the setup being
// added to it.
func (f *devFake) appChunkOf(w http.ResponseWriter, r *http.Request, setup bool) any {
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/octet-stream" {
		return refused(w, http.StatusUnsupportedMediaType, "send the bytes as application/octet-stream")
	}
	if r.ContentLength > appMaxChunk {
		return refused(w, http.StatusRequestEntityTooLarge, "a chunk is at most 16 MiB")
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 0 {
		return refused(w, http.StatusNotFound, "no such file")
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		return refused(w, http.StatusBadRequest, "offset must be the bytes already received")
	}
	id := r.PathValue("id")
	x := f.appLocked(id)
	if x == nil {
		if f.appsGone[id] {
			return refused(w, http.StatusGone, "this app was removed")
		}
		return appMissing(w)
	}
	up := x // what counts the bytes: the app, or the setup being added
	if setup {
		if x["adding"] == nil || asStr(asObj(x["adding"])["ready"]) != "" {
			return appRefuse(http.StatusConflict, "no-setup")
		}
		up = asObj(x["adding"])
	}
	files := asList(up["files"])
	if n >= len(files) {
		return refused(w, http.StatusNotFound, "no such file")
	}
	file := asObj(files[n])
	size, got := asNum(file["size"]), asNum(file["received"])
	if !setup && x["state"] != userapps.StateReceiving {
		if float64(offset) == size {
			return map[string]any{"received": size}
		}
		return fakeStatus{http.StatusConflict, map[string]any{"received": size}}
	}
	if float64(offset) != got {
		return fakeStatus{http.StatusConflict, map[string]any{"received": got}}
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, appMaxChunk+1))
	switch {
	case len(buf) > appMaxChunk:
		return refused(w, http.StatusRequestEntityTooLarge, "a chunk is at most 16 MiB")
	case err != nil:
		return refused(w, http.StatusBadRequest, fmt.Sprintf("reading the chunk: %v", err))
	case float64(offset)+float64(len(buf)) > size:
		return refused(w, http.StatusBadRequest, "these bytes go past the file's size")
	case len(buf) == 0:
		return map[string]any{"received": got}
	case asObj(appFilesDrive(x))["connected"] != true:
		return appRefuse(http.StatusConflict, userapps.CodeNotConnected)
	}
	got += float64(len(buf))
	file["received"] = got
	up["received"] = asNum(up["received"]) + float64(len(buf))
	f.appsChangedLocked()
	return map[string]any{"received": got}
}

func (f *devFake) appFinish(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case x["state"] != userapps.StateReceiving:
		return x
	case appBusy(x):
		return appRefuse(http.StatusConflict, "busy")
	}
	for _, fl := range asList(x["files"]) {
		if m := asObj(fl); asNum(m["received"]) < asNum(m["size"]) {
			return appRefuse(http.StatusConflict, "incomplete")
		}
	}
	id := asStr(x["id"])
	x["state"], x["error"] = userapps.StateReady, ""
	if asNum(x["used"]) == 0 {
		x["used"] = x["bytes"] // the uploads' bytes until a scan counts them all
	}
	switch src := asStr(x["source"]); {
	case userapps.Unpacks(src):
		x["state"], x["job"] = userapps.StateUnpacking, map[string]any{"kind": "unpack"}
		f.appLaterLocked("unpack", id, appTick)
	case !userapps.Installs(src):
		x["job"] = map[string]any{"kind": "scan"}
		f.appLaterLocked("scan", id, appTick)
	case userapps.HasChecksums(appFiles(x)):
		x["checked"], x["damaged"] = "", []any{}
		f.appVerifyLocked(x)
	default:
		x["checked"], x["damaged"] = userapps.CheckedUnchecked, []any{}
	}
	f.appsChangedLocked()
	return x
}

// appFiles are x's files as the record holds them.
func appFiles(x map[string]any) []userapps.File {
	var files []userapps.File
	for _, v := range asList(x["files"]) {
		m := asObj(v)
		files = append(files, userapps.File{Path: asStr(m["path"]), Size: int64(asNum(m["size"]))})
	}
	return files
}

// appVerifyLocked starts the check of x's files.
func (f *devFake) appVerifyLocked(x map[string]any) {
	x["job"] = map[string]any{"kind": "verify", "bytes": 0.0, "total": asNum(x["bytes"])}
	f.appLaterLocked("verify", asStr(x["id"]), appTick)
}

// appVerify is "Check files again" (userapps.Service.Verify).
func (f *devFake) appVerify(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case !appInstalls(x):
		return refused(w, http.StatusBadRequest, asStr(x["name"])+" has no installer to check")
	case x["state"] != userapps.StateReady:
		return appRefuse(http.StatusConflict, "not-ready")
	case x["running"] == true:
		return appRefuse(http.StatusConflict, "running")
	case asObj(appFilesDrive(x))["connected"] != true:
		return appRefuse(http.StatusConflict, "drive-not-connected")
	case appBusy(x):
		return appRefuse(http.StatusConflict, "busy")
	}
	x["checked"], x["damaged"] = "", []any{}
	if userapps.HasChecksums(appFiles(x)) || x["source"] == userapps.SourceInstallerArchive {
		f.appVerifyLocked(x)
	} else {
		x["checked"] = userapps.CheckedUnchecked
	}
	f.appsChangedLocked()
	return x
}

func (f *devFake) appChange(w http.ResponseWriter, r *http.Request) any {
	var req userapps.ChangeRequest
	if !strictBody(w, r, &req) {
		return nil
	}
	x := f.appLocked(r.PathValue("id"))
	if x == nil {
		return appMissing(w)
	}
	if appBusy(x) {
		return appRefuse(http.StatusConflict, "busy")
	}
	y := cloneDoc(x)
	if req.Name != nil {
		name, err := userapps.CleanName(*req.Name)
		if err != nil {
			return refused(w, http.StatusBadRequest, "name: "+err.Error())
		}
		y["name"] = name
	}
	installs := appInstalls(x)
	if req.Installer != nil && !installs {
		return refused(w, http.StatusBadRequest, fmt.Sprintf("installer: %s has no installer", asStr(x["name"])))
	}
	if req.Phase != nil && *req.Phase == userapps.PhaseInstall && !installs {
		return refused(w, http.StatusBadRequest, "phase: only an installer runs again")
	}
	if (req.Target != nil || req.Workdir != nil || req.Args != nil || req.Installer != nil || req.Phase != nil) && x["state"] != userapps.StateReady {
		return appRefuse(http.StatusConflict, "not-ready")
	}
	if req.Installer != nil {
		if !slices.Contains(asList(x["installers"]), any(*req.Installer)) {
			return refused(w, http.StatusBadRequest, fmt.Sprintf("installer: %q is none of its installers", *req.Installer))
		}
		y["installer"] = *req.Installer
	}
	if req.Target != nil {
		t := *req.Target
		var cand map[string]any
		for _, c := range asList(x["candidates"]) {
			if asStr(asObj(c)["target"]) == t {
				cand = asObj(c)
				break
			}
		}
		switch {
		case t == "":
			y["target"], y["workdir"] = "", ""
		case cand != nil:
			y["target"], y["workdir"], y["error"] = t, cand["workdir"], ""
			if req.Args == nil {
				y["args"] = deepCopyJSON(cand["args"])
			}
		default:
			if err := userapps.CheckTarget(t, installs); err != nil {
				return refused(w, http.StatusBadRequest, "target: "+err.Error())
			}
			y["target"], y["workdir"], y["error"] = t, path.Dir(t), ""
			if req.Args == nil {
				y["args"] = []any{}
			}
		}
	}
	if req.Workdir != nil {
		if err := userapps.CheckWorkdir(*req.Workdir, installs); err != nil {
			return refused(w, http.StatusBadRequest, "workdir: "+err.Error())
		}
		y["workdir"] = *req.Workdir
	}
	if req.Args != nil {
		args := *req.Args
		if args == nil {
			args = []string{}
		}
		if err := userapps.CheckArgs(args); err != nil {
			return refused(w, http.StatusBadRequest, "arguments: "+err.Error())
		}
		y["args"] = deepCopyJSON(stringsAny(args))
	}
	if req.Phase != nil {
		switch *req.Phase {
		case userapps.PhaseInstall:
			if !installs {
				return refused(w, http.StatusBadRequest, "phase: only an installer runs again")
			}
			y["phase"], y["error"] = userapps.PhaseInstall, ""
		case userapps.PhasePlay:
			y["phase"] = userapps.PhasePlay
		default:
			return refused(w, http.StatusBadRequest, fmt.Sprintf("phase: %q is none", *req.Phase))
		}
	}
	for k, v := range y {
		x[k] = v
	}
	if x["phase"] == userapps.PhaseInstall && x["state"] == userapps.StateReady && x["checked"] == "" && installs {
		// An app added before checks runs its installer again: checked first.
		f.appVerifyLocked(x)
	}
	f.appsChangedLocked()
	return x
}

func stringsAny(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func (f *devFake) appScan(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case x["state"] != userapps.StateReady:
		return appRefuse(http.StatusConflict, "not-ready")
	case x["running"] == true:
		return appRefuse(http.StatusConflict, "running")
	case appBusy(x):
		return appRefuse(http.StatusConflict, "busy")
	}
	cands := asList(x["candidates"])
	if len(cands) == 0 {
		switch {
		case !appInstalls(x):
			cands = appPortableCandidates(x)
		case x["phase"] == userapps.PhasePlay:
			cands = appInstalledCandidates(x)
		}
	}
	x["candidates"] = cands
	if x["target"] == "" && x["phase"] == userapps.PhasePlay {
		appAutoPick(x, cands, appInstalls(x))
	}
	x["error"] = ""
	if len(cands) == 0 {
		x["error"] = userapps.ErrNothingFound
	}
	f.appsChangedLocked()
	return x
}

func (f *devFake) appStart(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case f.doc("sunshine")["streaming"] != true:
		return appRefuse(http.StatusConflict, "not-streaming")
	case asObj(x["steam"])["status"] != userapps.SteamAdded:
		return appRefuse(http.StatusConflict, "not-in-steam-yet")
	case f.appGameRunningLocked():
		return appRefuse(http.StatusConflict, "game-running")
	}
	f.appRunLocked(x)
	f.appsChangedLocked()
	return map[string]bool{"started": true}
}

// appRunLocked starts x's tile: its installer, or its program.
func (f *devFake) appRunLocked(x map[string]any) {
	x["running"] = true
	if x["phase"] == userapps.PhaseInstall {
		f.appLaterLocked("run-end", asStr(x["id"]), appInstallRun)
		return
	}
	f.appLaterLocked("run-end", asStr(x["id"]), appPlayRun)
}

func (f *devFake) appReadd(w http.ResponseWriter, r *http.Request) any {
	x := f.appLocked(r.PathValue("id"))
	switch {
	case x == nil:
		return appMissing(w)
	case asObj(x["steam"])["status"] != userapps.SteamDeleted:
		return appRefuse(http.StatusConflict, "not-deleted")
	case appBusy(x):
		return appRefuse(http.StatusConflict, "busy")
	}
	key := asStr(x["key"])
	n := 0
	if _, s, ok := strings.Cut(key, "-"); ok {
		n, _ = strconv.Atoi(s)
	}
	x["key"] = fmt.Sprintf("%s-%d", asStr(x["id"]), n+1)
	x["steam"] = map[string]any{"status": userapps.SteamPending}
	f.appsChangedLocked()
	return x
}

func (f *devFake) appRemove(w http.ResponseWriter, r *http.Request) any {
	id := r.PathValue("id")
	x := f.appLocked(id)
	switch {
	case x == nil:
		return appMissing(w)
	case x["running"] == true:
		return appRefuse(http.StatusConflict, "running")
	case appBusy(x) && asObj(x["job"])["kind"] != "verify" && asObj(x["job"])["kind"] != "fetch": // a removal stops a check or a download
		return appRefuse(http.StatusConflict, "busy")
	}
	doc := f.doc("apps")
	doc["apps"] = slices.DeleteFunc(asList(doc["apps"]), func(v any) bool { return asStr(asObj(v)["id"]) == id })
	if p := f.placeLocked(appFilesDisk(x)); p != nil {
		p["free"] = asNum(p["free"]) + math.Max(asNum(x["used"]), asNum(x["received"]))
	}
	f.appsGone[id] = true
	f.appsChangedLocked()
	return fakeOK
}

func (f *devFake) appRestartSteam(w http.ResponseWriter, r *http.Request) any {
	if f.appGameRunningLocked() {
		return appRefuse(http.StatusConflict, "game-running")
	}
	st := asStr(f.doc("display")["state"])
	restarting := st == "gaming" || st == "streaming"
	if restarting {
		f.appLaterLocked("restart", "", appRestart)
	}
	return map[string]bool{"restarting": restarting}
}

// appsSteamStartedLocked is Steam's start: prepare adds the pending tiles.
func (f *devFake) appsSteamStartedLocked() bool {
	added := false
	for _, v := range asList(f.doc("apps")["apps"]) {
		x := asObj(v)
		if st := asObj(x["steam"]); st["status"] == userapps.SteamPending {
			x["steam"] = map[string]any{"status": userapps.SteamAdded, "gameid": appGameID(asStr(x["key"]))}
			added = true
		}
	}
	return added
}

// appLaterLocked runs step kind of app id after d, while the dev server
// runs (the contract tests' fakes stand still).
func (f *devFake) appLaterLocked(kind, id string, d time.Duration) {
	if f.d == nil {
		return
	}
	ctx := f.ctx
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if ctx.Err() == nil {
			f.appStepLocked(kind, id)
		}
	}()
}

// appStepLocked moves an app on by one step.
func (f *devFake) appStepLocked(kind, id string) {
	if kind == "restart" {
		if f.appsSteamStartedLocked() {
			f.appsChangedLocked()
		}
		return
	}
	x := f.appLocked(id)
	if x == nil {
		return
	}
	job := asObj(x["job"])
	switch kind {
	case "unpack":
		if job["kind"] != "unpack" {
			return
		}
		// An unpack that knows only the bytes written (bsdtar without its
		// position) keeps saying total 0 until it ends.
		known := asNum(job["total"])
		_, has := job["total"]
		bytesOnly := has && known == 0
		total := math.Max(known, 2*asNum(x["bytes"]))
		steps := float64(appUnpackStep)
		if bytesOnly {
			steps *= 20 // slower, so a preset's card can be read before it ends
		}
		done := math.Min(total, asNum(job["bytes"])+math.Ceil(total/steps))
		shown := total
		if bytesOnly {
			shown = 0
		}
		x["job"] = map[string]any{"kind": "unpack", "bytes": done, "total": shown}
		switch {
		case done >= total && x["source"] == userapps.SourceInstallerArchive:
			// An installer's archive: ready to install, nothing scanned.
			x["state"], x["job"], x["used"] = userapps.StateReady, nil, 2*asNum(x["bytes"])
			x["installers"], x["installer"] = []any{appSetupInstaller}, appSetupInstaller
			x["checked"], x["damaged"] = userapps.CheckedUnchecked, []any{}
		case done >= total:
			x["state"], x["job"] = userapps.StateReady, map[string]any{"kind": "scan"}
			f.appLaterLocked("scan", id, appTick)
		default:
			f.appLaterLocked("unpack", id, appTick)
		}
	case "scan":
		if job["kind"] != "scan" {
			return
		}
		x["job"] = nil
		if appInstalls(x) {
			cands := appInstalledCandidates(x)
			x["candidates"], x["used"] = cands, 3*asNum(x["bytes"])
			if len(cands) == 0 {
				x["error"] = userapps.ErrNothingFound
				break
			}
			x["phase"], x["error"] = userapps.PhasePlay, ""
			if x["target"] == "" {
				appAutoPick(x, cands, true)
			}
			break
		}
		cands := appPortableCandidates(x)
		x["candidates"], x["used"], x["error"] = cands, asNum(x["bytes"]), ""
		if x["source"] == userapps.SourceArchive {
			x["used"] = 2 * asNum(x["bytes"])
		}
		if len(cands) == 0 {
			x["error"] = userapps.ErrNothingFound
		} else if x["target"] == "" {
			appAutoPick(x, cands, false)
		}
	case "verify":
		if job["kind"] != "verify" {
			return
		}
		total := asNum(job["total"])
		done := math.Min(total, asNum(job["bytes"])+math.Min(math.Ceil(total/appVerifySteps), appVerifyStep))
		if done < total {
			x["job"] = map[string]any{"kind": "verify", "bytes": done, "total": total}
			f.appLaterLocked("verify", id, appTick)
			break
		}
		x["job"], x["damaged"] = nil, []any{}
		x["checked"] = userapps.CheckedUnchecked
		if userapps.HasChecksums(appFiles(x)) {
			x["checked"] = userapps.CheckedOK
		}
	case "fetch":
		ad := asObj(x["adding"])
		if job["kind"] != "fetch" || asStr(ad["ready"]) == "" {
			return
		}
		total := asNum(job["total"])
		done := math.Min(total, asNum(job["bytes"])+math.Ceil(total/appFetchSteps))
		ad["received"] = done
		asObj(asList(ad["files"])[0])["received"] = done
		if done < total {
			x["job"] = map[string]any{"kind": "fetch", "bytes": done, "total": total}
			f.appLaterLocked("fetch", id, appTick)
			break
		}
		x["job"] = nil
		appSetupDone(x)
	case "run-end":
		if x["running"] != true {
			return
		}
		x["running"] = false
		if x["phase"] == userapps.PhaseInstall {
			x["job"] = map[string]any{"kind": "scan"}
			f.appLaterLocked("scan", id, appTick)
		}
	default:
		return
	}
	f.appsChangedLocked()
}

// resumeAppsLocked moves on the jobs and runs a preset or a boot has.
func (f *devFake) resumeAppsLocked() {
	for _, v := range asList(f.doc("apps")["apps"]) {
		x := asObj(v)
		id := asStr(x["id"])
		switch {
		case asObj(x["job"])["kind"] == "unpack":
			f.appLaterLocked("unpack", id, appTick)
		case asObj(x["job"])["kind"] == "scan":
			f.appLaterLocked("scan", id, appTick)
		case asObj(x["job"])["kind"] == "verify":
			f.appLaterLocked("verify", id, appTick)
		case asObj(x["job"])["kind"] == "fetch":
			f.appLaterLocked("fetch", id, appTick)
		case x["running"] == true:
			f.appRunLocked(x)
		}
	}
}

// bootApps is Apps after a restart: no tile runs any more.
func bootApps(docs map[string]any) {
	for _, v := range asList(asObj(docs["apps"])["apps"]) {
		asObj(v)["running"] = false
	}
}

// appAutoPick sets what x starts when one candidate stands out: the only
// one of a portable app, the only Start menu entry after an install.
func appAutoPick(x map[string]any, cands []any, installed bool) {
	var pick map[string]any
	if installed {
		for _, c := range cands {
			if m := asObj(c); m["from"] == userapps.FromStartMenu {
				if pick != nil {
					return
				}
				pick = m
			}
		}
	} else if len(cands) == 1 {
		pick = asObj(cands[0])
	}
	if pick != nil {
		x["target"], x["workdir"], x["args"] = pick["target"], pick["workdir"], deepCopyJSON(pick["args"])
	}
}

// appSetupInstaller is the installer the fake's unpack of an installer's
// archive finds.
const appSetupInstaller = "setup/setup.exe"

func appInstalls(x map[string]any) bool { return userapps.Installs(asStr(x["source"])) }

// appFilesDisk and appFilesDrive are x's files place, its place in a
// document from before files_disk.
func appFilesDisk(x map[string]any) string {
	if d := asStr(x["files_disk"]); d != "" {
		return d
	}
	return asStr(x["disk"])
}

func appFilesDrive(x map[string]any) any {
	if d, ok := x["files_drive"]; ok {
		return d
	}
	return x["drive"]
}

// appExcluded is a program a scan never offers (userapps' scan filters).
func appExcluded(p string) bool {
	b := strings.ToLower(path.Base(p))
	for _, pre := range []string{"unins", "uninstall", "vcredist", "vc_redist", "dxsetup", "dotnet", "ue4prereqsetup",
		"dxwebsetup", "directx", "oalinst", "physx", "ueprereqsetup", "windowsdesktop-runtime", "ndp4",
		"easyanticheat", "beservice", "crashreportclient", "crashpad_handler"} {
		if strings.HasPrefix(b, pre) {
			return true
		}
	}
	return strings.Contains(b, "crashhandler")
}

func appCandidate(target, label, from string) map[string]any {
	return map[string]any{"target": target, "workdir": path.Dir(target), "args": []any{}, "label": label, "from": from}
}

// appPortableCandidates is what a scan of a portable app finds: its .exe
// files (an archive's: one named for it in its folder).
func appPortableCandidates(x map[string]any) []any {
	out := []any{}
	files := asList(x["files"])
	if x["source"] == userapps.SourceArchive && len(files) == 1 {
		dir := strings.TrimSuffix(asStr(asObj(files[0])["path"]), path.Ext(asStr(asObj(files[0])["path"])))
		return append(out, appCandidate("files/"+dir+"/"+dir+".exe", dir, userapps.FromFiles))
	}
	var paths []string
	for _, fl := range files {
		p := asStr(asObj(fl)["path"])
		if userapps.IsExe(p) && !appExcluded(p) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	for _, p := range paths {
		if len(out) == userapps.MaxCandidates {
			break
		}
		out = append(out, appCandidate("files/"+p, strings.TrimSuffix(path.Base(p), path.Ext(p)), userapps.FromFiles))
	}
	return out
}

// appInstalledCandidates is what an install run left: one Start menu
// entry, in a folder named for the app.
func appInstalledCandidates(x map[string]any) []any {
	dir := strings.Trim(strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`\/:*?"<>|`, r) {
			return -1
		}
		return r
	}, asStr(x["name"])), " .")
	if dir == "" {
		dir = "App"
	}
	return []any{appCandidate("pfx/drive_c/Program Files (x86)/"+dir+"/"+dir+".exe", asStr(x["name"]), userapps.FromStartMenu)}
}

// ---- tests of the fake itself

// appsFake is the fake on the idle preset, its routes by key.
func appsFake(t *testing.T) (*devFake, map[string]fakeHandler) {
	t.Helper()
	fx := testFixtures(t)
	p := fx.presets[defaultPreset]
	docs, err := fx.docs(p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f := newDevFake(nil, nil, p, docs, false)
	hs := map[string]fakeHandler{}
	f.routeTable(func(method, path string, access api.Access, h fakeHandler) { hs[method+" "+path] = h })
	return f, hs
}

// appCall runs one route of f, as register does: status and decoded answer.
func appCall(t *testing.T, f *devFake, h fakeHandler, method, target, body string, vals ...string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if strings.HasPrefix(body, "{") {
		r.Header.Set("Content-Type", "application/json")
	} else {
		r.Header.Set("Content-Type", "application/octet-stream")
	}
	for i := 0; i+1 < len(vals); i += 2 {
		r.SetPathValue(vals[i], vals[i+1])
	}
	w := httptest.NewRecorder()
	f.mu.Lock()
	v := h(w, r)
	f.mu.Unlock()
	code := http.StatusOK
	if st, ok := v.(fakeStatus); ok {
		code, v = st.code, st.v
	}
	var b []byte
	if v == nil {
		code, b = w.Code, w.Body.Bytes()
	} else {
		b, _ = json.Marshal(v)
	}
	out := map[string]any{}
	json.Unmarshal(b, &out)
	return code, out
}

func TestFakeApps(t *testing.T) {
	f, hs := appsFake(t)
	step := func(kind, id string) {
		f.mu.Lock()
		f.appStepLocked(kind, id)
		f.mu.Unlock()
	}
	free := asNum(f.placeLocked("/var")["free"])

	code, x := appCall(t, f, hs["POST /apps"], "POST", "/api/v1/apps", `{"name":"  Game ","source":"archive","disk":"/state","files":[{"path":"Game.zip","size":10}]}`)
	if code != http.StatusCreated || x["id"] != "anewaaaaaab" || x["key"] != "anewaaaaaab" || x["name"] != "Game" || x["disk"] != "/var" ||
		x["state"] != "receiving" || asObj(x["steam"])["status"] != "pending" {
		t.Fatalf("add: %d %v", code, x)
	}
	if got := asNum(f.placeLocked("/var")["free"]); got != free-10 {
		t.Errorf("free after add: %v, want %v", got, free-10)
	}
	id := "anewaaaaaab"
	chunk := func(off, body string) (int, map[string]any) {
		return appCall(t, f, hs["PUT /apps/{id}/files/{n}"], "PUT", "/api/v1/apps/"+id+"/files/0?offset="+off, body, "id", id, "n", "0")
	}
	if code, b := chunk("0", "abcd"); code != 200 || b["received"] != 4.0 {
		t.Fatalf("chunk: %d %v", code, b)
	}
	if code, b := chunk("0", "abcd"); code != http.StatusConflict || b["received"] != 4.0 {
		t.Errorf("a chunk at the wrong offset: %d %v, want 409 received 4", code, b)
	}
	if code, b := chunk("4", "0123456789"); code != http.StatusBadRequest || b["error"] != "these bytes go past the file's size" {
		t.Errorf("past the size: %d %v", code, b)
	}
	finish := func() (int, map[string]any) {
		return appCall(t, f, hs["POST /apps/{id}/finish"], "POST", "/api/v1/apps/"+id+"/finish", "", "id", id)
	}
	if code, b := finish(); code != http.StatusConflict || b["reason"] != "incomplete" {
		t.Errorf("finish while incomplete: %d %v", code, b)
	}
	chunk("4", "efghij")
	if code, b := finish(); code != 200 || b["state"] != "unpacking" || asObj(b["job"])["kind"] != "unpack" {
		t.Fatalf("finish: %d %v", code, b)
	}
	for i := 0; i < appUnpackStep; i++ {
		step("unpack", id)
	}
	x = f.appLocked(id)
	if x["state"] != "ready" || asObj(x["job"])["kind"] != "scan" {
		t.Fatalf("after the unpack: %v %v", x["state"], x["job"])
	}
	step("scan", id)
	if x["job"] != nil || x["target"] != "files/Game/Game.exe" || x["workdir"] != "files/Game" || x["used"] != 20.0 {
		t.Errorf("after the scan: target %v workdir %v used %v job %v", x["target"], x["workdir"], x["used"], x["job"])
	}

	if code, b := appCall(t, f, hs["POST /apps/{id}/start"], "POST", "/api/v1/apps/"+id+"/start", "", "id", id); code != 409 || b["reason"] != "not-streaming" {
		t.Errorf("start without a stream: %d %v", code, b)
	}
	f.doc("sunshine")["streaming"] = true
	if code, b := appCall(t, f, hs["POST /apps/{id}/start"], "POST", "/api/v1/apps/"+id+"/start", "", "id", id); code != 409 || b["reason"] != "not-in-steam-yet" {
		t.Errorf("start before Steam restarted: %d %v", code, b)
	}
	f.doc("display")["state"] = "streaming"
	if code, b := appCall(t, f, hs["POST /apps/restart-steam"], "POST", "/api/v1/apps/restart-steam", ""); code != 200 || b["restarting"] != true {
		t.Errorf("restart Steam: %d %v", code, b)
	}
	step("restart", "")
	if st := asObj(x["steam"]); st["status"] != "added" || st["gameid"] != appGameID(id) {
		t.Errorf("after the restart: %v", st)
	}
	if code, b := appCall(t, f, hs["POST /apps/{id}/start"], "POST", "/api/v1/apps/"+id+"/start", "", "id", id); code != 200 || b["started"] != true || x["running"] != true {
		t.Errorf("start: %d %v", code, b)
	}
	if code, b := appCall(t, f, hs["POST /apps/restart-steam"], "POST", "/api/v1/apps/restart-steam", ""); code != 409 || b["reason"] != "game-running" {
		t.Errorf("restart Steam while it runs: %d %v", code, b)
	}
	if code, b := appCall(t, f, hs["DELETE /apps/{id}"], "DELETE", "/api/v1/apps/"+id, "", "id", id); code != 409 || b["reason"] != "running" {
		t.Errorf("remove while it runs: %d %v", code, b)
	}
	step("run-end", id)

	if code, b := appCall(t, f, hs["PUT /apps/{id}"], "PUT", "/api/v1/apps/"+id, `{"target":"pfx/drive_c/windows/notepad.exe"}`, "id", id); code != 400 || !strings.HasPrefix(asStr(b["error"]), "target: ") {
		t.Errorf("a target in Wine: %d %v", code, b)
	}
	if code, b := appCall(t, f, hs["PUT /apps/{id}"], "PUT", "/api/v1/apps/"+id, `{"target":"files/Game/Other.exe","args":["-w","two words"]}`, "id", id); code != 200 ||
		b["workdir"] != "files/Game" || len(asList(b["args"])) != 2 {
		t.Errorf("a typed target: %d %v", code, b)
	}
	if code, b := appCall(t, f, hs["POST /apps/{id}/readd"], "POST", "/api/v1/apps/"+id+"/readd", "", "id", id); code != 409 || b["reason"] != "not-deleted" {
		t.Errorf("readd of a tile Steam has: %d %v", code, b)
	}
	x["steam"] = map[string]any{"status": "deleted"}
	if code, b := appCall(t, f, hs["POST /apps/{id}/readd"], "POST", "/api/v1/apps/"+id+"/readd", "", "id", id); code != 200 || b["key"] != id+"-1" || asObj(b["steam"])["status"] != "pending" {
		t.Errorf("readd: %d %v", code, b)
	}
	if code, _ := appCall(t, f, hs["DELETE /apps/{id}"], "DELETE", "/api/v1/apps/"+id, "", "id", id); code != 200 || f.appLocked(id) != nil {
		t.Errorf("remove: %d", code)
	}
	if code, b := chunk("10", "x"); code != http.StatusGone {
		t.Errorf("a chunk for a removed app: %d %v", code, b)
	}
}

func TestFakeAppsInstall(t *testing.T) {
	f, hs := appsFake(t)
	body := `{"name":"Setup","source":"installer","disk":"/var/mnt/Games","files":[{"path":"setup_x.exe","size":2},{"path":"setup_x-1.bin","size":0}]}`
	code, x := appCall(t, f, hs["POST /apps"], "POST", "/api/v1/apps", body)
	if code != http.StatusCreated || x["installer"] != "setup_x.exe" || x["phase"] != "install" || asObj(x["drive"])["label"] != "Games" {
		t.Fatalf("add: %d %v", code, x)
	}
	id := asStr(x["id"])
	appCall(t, f, hs["PUT /apps/{id}/files/{n}"], "PUT", "/api/v1/apps/"+id+"/files/0?offset=0", "MZ", "id", id, "n", "0")
	if code, b := appCall(t, f, hs["POST /apps/{id}/finish"], "POST", "/api/v1/apps/"+id+"/finish", "", "id", id); code != 200 || b["state"] != "ready" || b["job"] != nil {
		t.Fatalf("finish: %d %v", code, b)
	}
	m := f.appLocked(id)
	m["steam"], m["running"] = map[string]any{"status": "added", "gameid": appGameID(id)}, true
	f.mu.Lock()
	f.appStepLocked("run-end", id)
	f.mu.Unlock()
	if m["running"] != false || asObj(m["job"])["kind"] != "scan" || m["phase"] != "install" {
		t.Fatalf("after the run: %v %v %v", m["running"], m["job"], m["phase"])
	}
	f.mu.Lock()
	f.appStepLocked("scan", id)
	f.mu.Unlock()
	if m["phase"] != "play" || m["target"] != "pfx/drive_c/Program Files (x86)/Setup/Setup.exe" || m["used"] != 6.0 {
		t.Errorf("after the scan: %v %v %v", m["phase"], m["target"], m["used"])
	}

	for _, c := range []struct{ body, want string }{
		{`{"name":"A","source":"exe","disk":"/var","files":[{"path":"a.exe","size":1}]}`, ""},
		{`{"name":"B","source":"exe","disk":"/var","files":[{"path":"b.exe","size":1}]}`, ""},
		{`{"name":"C","source":"exe","disk":"/var","files":[{"path":"c.exe","size":1}]}`, "too-many"},
	} {
		code, b := appCall(t, f, hs["POST /apps"], "POST", "/api/v1/apps", c.body)
		if c.want == "" && code != http.StatusCreated || c.want != "" && b["reason"] != c.want {
			t.Errorf("%s: %d %v, want %q", c.body, code, b, c.want)
		}
	}
	f.doc("apps")["apps"] = []any{}
	f.placeLocked("/var")["free"] = 5.0
	if code, b := appCall(t, f, hs["POST /apps"], "POST", "/api/v1/apps", `{"name":"D","source":"exe","disk":"/var","files":[{"path":"d.exe","size":9}]}`); code != http.StatusInsufficientStorage ||
		b["code"] != "no-space" || b["need"] != 9.0 || b["free"] != 5.0 {
		t.Errorf("no room: %d %v", code, b)
	}
	f.doc("apps")["proton"] = false
	if code, b := appCall(t, f, hs["POST /apps"], "POST", "/api/v1/apps", `{"name":"D","source":"exe","disk":"/var","files":[{"path":"d.exe","size":1}]}`); code != 409 || b["reason"] != "no-proton" {
		t.Errorf("without Proton: %d %v", code, b)
	}
}

func TestAppFakeID(t *testing.T) {
	for n, want := range map[int]string{1: "anewaaaaaab", 32: "anewaaaaaba", 33: "anewaaaaabb"} {
		if got := appFakeID(n); got != want || !userapps.ValidID(got) {
			t.Errorf("appFakeID(%d) = %q, want %q", n, got, want)
		}
	}
}

// The base fixture lists the ready-made setups as vosd does.
func TestAppsReadyFixture(t *testing.T) {
	raw, err := os.ReadFile("fixtures/base/apps.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Ready []userapps.DocReady `json:"ready"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(doc.Ready, userapps.ReadyList()) {
		t.Errorf("fixtures/base/apps.json lists\n%+v\nvosd lists\n%+v", doc.Ready, userapps.ReadyList())
	}
}
