package userapps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
)

// AddRequest is POST /apps's body.
type AddRequest struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Disk      string `json:"disk"`
	FilesDisk string `json:"files_disk"`
	Files     []File `json:"files"`
	Installer string `json:"installer"`
}

// apiError is a refusal with its status and JSON body.
type apiError struct {
	status int
	body   map[string]any
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %v", e.status, e.body) }

func refuse(status int, reason string) error {
	return &apiError{status, map[string]any{"reason": reason}}
}

// isRefusal says err is refuse(_, reason).
func isRefusal(err error, reason string) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.body["reason"] == reason
}

func badRequest(format string, args ...any) error {
	return &apiError{400, map[string]any{"error": fmt.Sprintf(format, args...)}}
}

// Add records a new app and makes its root (docs/CONTRACTS.md "Apps",
// Adding).
func (s *Service) Add(req AddRequest) (*App, error) {
	name, err := CleanName(req.Name)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	files := slices.Clone(req.Files)
	inst := req.Installer
	var installers []string
	if req.Source == SourceInstaller {
		installers = RankInstallers(req.Source, files)
		switch {
		case inst != "" && !slices.Contains(installers, inst):
			if err := CheckFiles(req.Source, files, inst); err != nil {
				return nil, badRequest("%v", err)
			}
			return nil, badRequest("%q is not an installer VaporOS can run", inst)
		case len(installers) == 0:
			return nil, badRequest("no installer: none of the files is an .exe or .msi VaporOS can run")
		case inst == "":
			inst = installers[0]
		}
	}
	if err := CheckFiles(req.Source, files, inst); err != nil {
		return nil, badRequest("%v", err)
	}
	disk := normalDisk(req.Disk)
	if disk == "" || !s.placeOK(disk) {
		return nil, badRequest("%q is no drive apps can go on", req.Disk)
	}
	filesDisk := disk
	if req.FilesDisk != "" {
		filesDisk = normalDisk(req.FilesDisk)
		if filesDisk != disk && !Installs(req.Source) {
			return nil, badRequest("only an installer's files may be kept on another drive")
		}
		if filesDisk == "" || !s.placeOK(filesDisk) {
			return nil, badRequest("%q is no drive apps can go on", req.FilesDisk)
		}
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	need := total
	if Unpacks(req.Source) {
		// The archive, and at least as much again unpacked.
		need = 2 * total
	}
	// Steam's files are vapor's: read before the record's lock.
	taken := s.steamIDs()
	ms, err := s.mounts()
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	var a *App
	_, err = s.change(func(r *Record) error {
		receiving, lack := s.uploadsLocked(r, filesDisk)
		if receiving >= maxReceiving {
			return refuse(409, "too-many")
		}
		if !readSteamJSON().Proton {
			return refuse(409, "no-proton")
		}
		driveRefusal := func(d string) error {
			return &apiError{409, map[string]any{"reason": "drive", "disk": d}}
		}
		uuid, why := s.judge(ms, disk)
		if why != "" {
			return driveRefusal(disk)
		}
		filesUUID := uuid
		if filesDisk != disk {
			if filesUUID, why = s.judge(ms, filesDisk); why != "" {
				return driveRefusal(filesDisk)
			}
		}
		f, err := Folder(filesDisk)
		if err != nil {
			return driveRefusal(filesDisk)
		}
		free, err := s.free(f.Base)
		if err != nil {
			return driveRefusal(filesDisk)
		}
		room := max(int64(min(free, 1<<62))-Reserve(f.System), 0)
		if need := need + lack; need > room {
			return &apiError{507, map[string]any{"code": ErrNoSpace, "need": need, "free": room, "disk": filesDisk}}
		}
		id, err := NewID(r, nil)
		if err != nil {
			return err
		}
		key, err := ChooseKey(r, id, taken)
		if err != nil {
			return err
		}
		phase := PhasePlay
		if Installs(req.Source) {
			phase = PhaseInstall
		}
		a = &App{ID: id, Key: key, Name: name, Kind: KindWindows, Source: req.Source, Disk: disk, UUID: uuid,
			FilesDisk: filesDisk, FilesUUID: filesUUID, Files: files, Installer: inst, Installers: nonNil(installers),
			State: StateReceiving, Phase: phase, Args: []string{}, Candidates: []Candidate{}, Created: Timestamp(s.now())}
		if err := a.Validate(); err != nil {
			return badRequest("%v", err)
		}
		r.Apps = append(r.Apps, a)
		return nil
	})
	if errors.Is(err, ErrTooLarge) {
		err = refuse(409, "too-many")
	}
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	st := s.state(a.ID)
	st.op = "add"
	st.received = make([]int64, len(a.Files))
	s.mu.Unlock()

	if err := s.makeRoot(a); err != nil {
		log.Printf("apps: %s: making its folder: %v", a.ID, err)
		s.mu.Lock()
		s.states[a.ID].op = ""
		s.mu.Unlock()
		if rerr := s.remove(a.ID); rerr != nil {
			log.Printf("apps: %s: removing it again: %v", a.ID, rerr)
		}
		return nil, fmt.Errorf("making the app's folder: %w", err)
	}
	s.end(a.ID)
	s.steam("an app was added")
	return a, nil
}

// uploadsLocked counts the uploads under way, apps receiving and setups
// being added alike, and what those on the drive disk still lack. Under
// s.mu.
func (s *Service) uploadsLocked(r *Record, disk string) (n int, lack int64) {
	for _, x := range r.Apps {
		if x.State != StateReceiving && x.Adding == nil {
			continue
		}
		n++
		if x.FilesDisk == disk {
			lack += s.lackLocked(x)
		}
	}
	return n, lack
}

// lackLocked is what x still lacks of the files it receives. Under s.mu.
func (s *Service) lackLocked(x *App) int64 {
	var lack int64
	st := s.states[x.ID]
	count := func(files []File, rec []int64) {
		for i, f := range files {
			var got int64
			if i < len(rec) {
				got = rec[i]
			}
			lack += max(f.Size-got, 0)
		}
	}
	var rec, addRec []int64
	if st != nil {
		rec, addRec = st.received, st.addReceived
	}
	if x.State == StateReceiving {
		count(x.Files, rec)
	}
	if x.Adding != nil {
		count(x.Adding.Files, addRec)
	}
	return lack
}

// uploading is the files a is receiving: its own (setup false), or the
// setup's being added to it, nil when none is.
func (a *App) uploading(setup bool) []File {
	if !setup {
		return a.Files
	}
	if a.Adding == nil {
		return nil
	}
	return a.Adding.Files
}

// rec is what each file of an upload has received: the app's own, or the
// added setup's.
func (st *appState) rec(setup bool) *[]int64 {
	if setup {
		return &st.addReceived
	}
	return &st.received
}

// makeRoot makes a's root as vapor's: the root 0700, the folders above
// and in it 0755, on a game drive the marker, then .vaporos/start; and
// files/ with each upload's folder and each empty file complete, in the
// root or, for a split app, in its files root (its own marker first).
func (s *Service) makeRoot(a *App) error {
	p, err := a.Place()
	if err != nil {
		return err
	}
	// Each root's marker comes right after its folder: a root a failed add
	// leaves is then one removal finds as this drive's and trashes.
	if err := s.makeDir(p); err != nil {
		return err
	}
	if !p.System {
		if err := gamedrive.WriteMarker(p, a.UUID, s.uid, s.gid); err != nil {
			return err
		}
	}
	if err := gamerfs.WriteFile(p.Base, path.Join(p.Rel, StartRel), nil, 0o644, s.uid, s.gid, gamerfs.DirPerm(0o755)); err != nil {
		return err
	}
	fp, err := a.FilesPlace()
	if err != nil {
		return err
	}
	if a.Split() {
		if err := s.makeDir(fp); err != nil {
			return err
		}
		if !fp.System {
			if err := gamedrive.WriteMarker(fp, a.FilesUUID, s.uid, s.gid); err != nil {
				return err
			}
		}
	}
	if err := gamerfs.MkdirAll(fp.Base, path.Join(fp.Rel, filesDir), 0o755, s.uid, s.gid); err != nil {
		return err
	}
	for _, f := range a.Files {
		rel := filesRel(fp, f.Path)
		if err := gamerfs.MkdirAll(fp.Base, path.Dir(rel), 0o755, s.uid, s.gid); err != nil {
			return err
		}
		if f.Size == 0 {
			if err := gamerfs.WriteFile(fp.Base, rel, nil, 0o644, s.uid, s.gid, gamerfs.DirPerm(0o755)); err != nil {
				return err
			}
		}
	}
	return nil
}

// makeDir makes a root's folder p: the folders above it 0755, it 0700.
func (s *Service) makeDir(p gamedrive.Place) error {
	if err := gamerfs.MkdirAll(p.Base, path.Dir(p.Rel), 0o755, s.uid, s.gid); err != nil {
		return err
	}
	return gamerfs.MkdirAll(p.Base, p.Rel, 0o700, s.uid, s.gid)
}

// normalDisk is disk as the record spells it, "" for no place.
func normalDisk(disk string) string {
	p, err := folders().For(disk)
	if err != nil {
		return ""
	}
	return p.Disk
}

// Chunk writes body at offset into file n of app id (docs/CONTRACTS.md
// "Apps", Uploads) and answers what that file has received.
func (s *Service) Chunk(id string, n int, offset int64, body io.Reader) (int64, error) {
	return s.chunk(id, false, n, offset, body)
}

// ChunkSetup is Chunk for file n of the setup being added to app id.
func (s *Service) ChunkSetup(id string, n int, offset int64, body io.Reader) (int64, error) {
	return s.chunk(id, true, n, offset, body)
}

func (s *Service) chunk(id string, setup bool, n int, offset int64, body io.Reader) (int64, error) {
	s.mu.Lock()
	r, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return 0, err
	}
	a := r.Find(id)
	if a == nil {
		s.mu.Unlock()
		if r.IsRetired(id) {
			return 0, &apiError{410, map[string]any{"error": "this app was removed"}}
		}
		return 0, &apiError{404, map[string]any{"error": "no such app"}}
	}
	// A ready-made setup takes no bytes from a browser.
	if setup && (a.Adding == nil || a.Adding.Ready != "") {
		s.mu.Unlock()
		return 0, refuse(409, "no-setup")
	}
	files := slices.Clone(a.uploading(setup))
	if n < 0 || n >= len(files) {
		s.mu.Unlock()
		return 0, &apiError{404, map[string]any{"error": "no such file"}}
	}
	size := files[n].Size
	if !setup && a.State != StateReceiving {
		s.mu.Unlock()
		if offset == size {
			return size, nil
		}
		return 0, &apiError{409, map[string]any{"received": size}}
	}
	st := s.state(id)
	switch st.op {
	case "remove":
		s.mu.Unlock()
		return 0, &apiError{410, map[string]any{"error": "this app was removed"}}
	case "add", "setup":
		s.mu.Unlock()
		return 0, refuse(409, "busy")
	}
	a = a.Clone()
	s.mu.Unlock()

	st.up.Lock()
	defer st.up.Unlock()
	// A change that began while this chunk waited for the lock goes first.
	s.mu.Lock()
	op := st.op
	s.mu.Unlock()
	switch op {
	case "remove":
		return 0, &apiError{410, map[string]any{"error": "this app was removed"}}
	case "finish", "add", "setup":
		return 0, refuse(409, "busy")
	}
	if setup {
		// The setup this chunk is for: one cancelled while it waited is gone.
		s.mu.Lock()
		var cur *App
		if r, err := s.load(); err == nil {
			cur = r.Find(id)
		}
		same := cur != nil && cur.Adding != nil && cur.Adding.Created == a.Adding.Created &&
			slices.Equal(cur.Adding.Files, files)
		s.mu.Unlock()
		if !same {
			return 0, refuse(409, "no-setup")
		}
	}
	got, err := s.received(id, setup, n)
	if err != nil {
		return 0, err
	}
	if got == size && size > 0 {
		// Every byte is there: a rename that failed, or vosd stopping
		// before it, is done now.
		if err := s.completeAt(a, files[n]); isRefusal(err, "incomplete") {
			// What was kept is not what the drive holds: ask it again.
			s.mu.Lock()
			*st.rec(setup) = nil
			s.mu.Unlock()
			if got, err = s.received(id, setup, n); err != nil {
				return 0, err
			}
		} else if err != nil {
			return 0, err
		}
	}
	if offset != got {
		return 0, &apiError{409, map[string]any{"received": got}}
	}
	buf, err := io.ReadAll(io.LimitReader(body, maxChunk+1))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || len(buf) > maxChunk {
		return 0, &apiError{413, map[string]any{"error": "a chunk is at most 16 MiB"}}
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return 0, &apiError{408, map[string]any{"error": "the chunk took too long; send it again"}}
	}
	if err != nil {
		return 0, &apiError{400, map[string]any{"error": fmt.Sprintf("reading the chunk: %v", err)}}
	}
	if offset+int64(len(buf)) > size {
		return 0, &apiError{400, map[string]any{"error": "these bytes go past the file's size"}}
	}
	if len(buf) == 0 {
		return got, nil
	}
	// Never into the folder a drive that is not there leaves behind.
	ms, err := s.mounts()
	if err != nil {
		return 0, err
	}
	if _, err := LocateFiles(ms, a); err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return 0, refuse(409, code)
		}
		return 0, err
	}
	p, err := a.FilesPlace()
	if err != nil {
		return 0, err
	}
	final := filesRel(p, files[n].Path)
	part := final + partSuffix
	// A complete file is never opened again as a new part and written over.
	if done, err := fileSize(p.Base, final); err == nil && done == size {
		s.setReceived(id, setup, n, size)
		return 0, &apiError{409, map[string]any{"received": size}}
	}
	// No folder is made here: makeRoot made them, and a drive unmounted
	// since Locate leaves an empty mount point where none must appear.
	f, err := gamerfs.OpenWriteAt(p.Base, part, 0o644, s.uid, s.gid, gamerfs.NoMkdir())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, refuse(409, CodeFilesMissing)
	}
	if err != nil {
		return 0, fmt.Errorf("opening %s: %w", part, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if fi.Size() != offset {
		have := min(fi.Size(), size)
		if have == size {
			if err := s.completeAt(a, files[n]); err != nil {
				return 0, err
			}
		}
		s.setReceived(id, setup, n, have)
		return 0, &apiError{409, map[string]any{"received": have}}
	}
	_, werr := f.WriteAt(buf, offset)
	if werr == nil {
		if free, err := s.free(p.Base); err == nil && int64(min(free, 1<<62)) < Reserve(p.System) {
			werr = syscall.ENOSPC
		}
	}
	if werr != nil {
		if terr := f.Truncate(offset); terr != nil {
			log.Printf("apps: %s: cutting %s back: %v", id, part, terr)
		}
		if errors.Is(werr, syscall.ENOSPC) || errors.Is(werr, syscall.EDQUOT) {
			return 0, &apiError{507, map[string]any{"code": ErrNoSpace}}
		}
		return 0, werr
	}
	now := offset + int64(len(buf))
	if now == size {
		if err := f.Sync(); err != nil {
			return 0, err
		}
		if err := gamerfs.Rename(p.Base, part, path.Base(final)); err != nil {
			return 0, fmt.Errorf("completing %s: %w", final, err)
		}
	}
	s.setReceived(id, setup, n, now)
	s.mu.Lock()
	s.chunkAt = s.now()
	tell := now == size || s.chunkAt.Sub(s.tellAt) >= progressGap
	if tell {
		s.tellAt = s.chunkAt
	}
	s.mu.Unlock()
	if tell {
		s.changed()
	}
	return now, nil
}

// received is what file n of app id (of the setup being added to it) has,
// read from the drive the first time.
func (s *Service) received(id string, setup bool, n int) (int64, error) {
	s.mu.Lock()
	r, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return 0, err
	}
	a := r.Find(id)
	st := s.state(id)
	if a == nil {
		s.mu.Unlock()
		return 0, &apiError{410, map[string]any{"error": "this app was removed"}}
	}
	files := slices.Clone(a.uploading(setup))
	if n >= len(files) {
		s.mu.Unlock()
		if setup {
			return 0, refuse(409, "no-setup")
		}
		return 0, &apiError{410, map[string]any{"error": "this app was removed"}}
	}
	if have := *st.rec(setup); have != nil && len(have) == len(files) {
		got := have[n]
		s.mu.Unlock()
		return got, nil
	}
	a = a.Clone()
	s.mu.Unlock()
	ms, err := s.mounts()
	if err != nil {
		return 0, err
	}
	rec, err := s.readReceived(a, files, ms)
	if err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return 0, refuse(409, code)
		}
		return 0, err
	}
	s.mu.Lock()
	*st.rec(setup) = rec
	s.mu.Unlock()
	return rec[n], nil
}

// completeAt makes a's file f complete on the drive (completePart), after
// the place's judgement.
func (s *Service) completeAt(a *App, f File) error {
	ms, err := s.mounts()
	if err != nil {
		return err
	}
	if _, err := LocateFiles(ms, a); err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return refuse(409, code)
		}
		return err
	}
	p, err := a.FilesPlace()
	if err != nil {
		return err
	}
	return completePart(p, f)
}

// completePart makes sure f is at its path: a .vos-part that holds every
// byte (a rename that failed, or vosd stopping between the fsync and the
// rename) is fsynced and renamed now. Anything else is 409 incomplete. It
// never creates a file.
func completePart(p gamedrive.Place, f File) error {
	final := filesRel(p, f.Path)
	n, err := fileSize(p.Base, final)
	switch {
	case err == nil && n == f.Size:
		return nil
	case err == nil:
		return refuse(409, "incomplete")
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	part := final + partSuffix
	pf, err := gamerfs.Open(p.Base, part)
	if errors.Is(err, fs.ErrNotExist) {
		return refuse(409, "incomplete")
	}
	if err != nil {
		return err
	}
	defer pf.Close()
	fi, err := pf.Stat()
	if err != nil {
		return err
	}
	if fi.Size() != f.Size {
		return refuse(409, "incomplete")
	}
	if err := pf.Sync(); err != nil {
		return err
	}
	if err := gamerfs.Rename(p.Base, part, path.Base(final)); err != nil {
		return fmt.Errorf("completing %s: %w", final, err)
	}
	return nil
}

func (s *Service) setReceived(id string, setup bool, n int, got int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.states[id]; st != nil && n < len(*st.rec(setup)) {
		(*st.rec(setup))[n] = got
	}
}

// Finish ends an app's upload: an installer is ready, a portable program
// scanned, a zip unpacked and then scanned. An app no longer receiving is
// answered as it is.
func (s *Service) Finish(id string) (*App, error) {
	s.mu.Lock()
	r, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	a := r.Find(id)
	if a == nil {
		s.mu.Unlock()
		return nil, &apiError{404, map[string]any{"error": "no such app"}}
	}
	if a.State != StateReceiving {
		s.mu.Unlock()
		return a.Clone(), nil
	}
	if !s.begin(id, "finish") {
		s.mu.Unlock()
		return nil, refuse(409, "busy")
	}
	st := s.states[id]
	s.mu.Unlock()

	a = a.Clone()
	if err := s.complete(id, a, false, st); err != nil {
		s.mu.Lock()
		st.received = nil // read from the drive again next time
		s.mu.Unlock()
		s.end(id)
		return nil, err
	}
	s.mu.Lock()
	var out *App
	_, err = s.change(func(r *Record) error {
		x := r.Find(id)
		if x == nil {
			return &apiError{404, map[string]any{"error": "no such app"}}
		}
		x.State, x.Error = StateReady, ""
		if x.Unpacks() {
			x.State = StateUnpacking
		}
		if x.Source == SourceInstaller {
			// Its files are checked when they carry a list, before its
			// first install run (Checking the files).
			x.Checked, x.Damaged = CheckedUnchecked, []string{}
			if HasChecksums(x.Files) {
				x.Checked = CheckedNone
			}
		}
		var bytes int64
		for _, f := range x.Files {
			bytes += f.Size
		}
		if x.Split() {
			x.FilesUsed = bytes
		} else if x.ScannedAt == "" {
			// used is the uploads' bytes until a scan counts them all.
			x.Used = bytes
		}
		out = x.Clone()
		return nil
	})
	if err != nil {
		st.op = ""
		s.mu.Unlock()
		s.changed()
		return nil, err
	}
	st.received = nil
	switch {
	case out.Unpacks():
		st.op, st.job = "unpack", &Job{Kind: "unpack"}
	case out.Portable():
		st.op, st.job = "scan", &Job{Kind: "scan"}
	case out.Checked == CheckedNone:
		st.op, st.job = "verify", &Job{Kind: "verify"}
	default:
		st.op = ""
	}
	s.mu.Unlock()
	s.changed()
	switch {
	case out.Unpacks():
		s.background(func(ctx context.Context) { s.unpackThenScan(ctx, id) })
	case out.Portable():
		s.background(func(ctx context.Context) { s.scanReady(ctx, id) })
	case out.Checked == CheckedNone:
		s.background(func(ctx context.Context) { s.verifyApp(ctx, id) })
	}
	return out, nil
}

// complete is Finish's check, with no chunk running (st.up held): every
// file a receives (its own, or the added setup's) has all its bytes, and
// is at its path on the drive.
func (s *Service) complete(id string, a *App, setup bool, st *appState) error {
	st.up.Lock()
	defer st.up.Unlock()
	files := a.uploading(setup)
	for i := range files {
		got, err := s.received(id, setup, i)
		if err != nil {
			return err
		}
		if got < files[i].Size {
			return refuse(409, "incomplete")
		}
	}
	ms, err := s.mounts()
	if err != nil {
		return err
	}
	if _, err := LocateFiles(ms, a); err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return refuse(409, code)
		}
		return err
	}
	p, err := a.FilesPlace()
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := completePart(p, f); err != nil {
			return err
		}
	}
	return nil
}

// background runs f with the service's context, Run waiting for it.
func (s *Service) background(f func(ctx context.Context)) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f(s.base)
	}()
}

// unpackThenScan unpacks an archive app (its op is "unpack"), then scans
// a portable one or lists a setup's installers; a failed unpack leaves
// the app failed.
func (s *Service) unpackThenScan(ctx context.Context, id string) {
	s.mu.Lock()
	r, err := s.load()
	var a *App
	if err == nil {
		if x := r.Find(id); x != nil {
			a = x.Clone()
		}
	}
	s.mu.Unlock()
	if a == nil || len(a.Files) != 1 {
		s.end(id)
		return
	}
	// A game drive that is not there leaves an empty mount point, where the
	// archive is missing too: the unpack waits for the drive.
	ms, err := s.mounts()
	if err == nil {
		_, err = LocateFiles(ms, a)
	}
	if err != nil {
		log.Printf("apps: %s: the unpack waits for its drive: %v", id, err)
		s.end(id) // stays unpacking: resume runs it once the drive is back
		return
	}
	if p, perr := a.FilesPlace(); perr == nil {
		if _, zerr := fileSize(p.Base, filesRel(p, a.Files[0].Path)); errors.Is(zerr, fs.ErrNotExist) {
			// The command deletes the archive last: this one was unpacked.
			s.unpackedBefore(ctx, a)
			return
		}
	}
	var res UnpackResult
	err = s.runJob(ctx, "unpack", unpackLimit(a.Files[0].Size),
		[]string{"unpack", "--files-root", a.FilesRoot(), "--archive=" + a.Files[0].Path}, &res, s.jobProgress(id))
	if err != nil {
		s.unpackFailed(ctx, id, err)
		return
	}
	s.unpacked(ctx, id, &res)
}

// unpackedBefore goes on with an app whose archive is gone: a portable
// one is scanned, a setup's installers are listed again first.
func (s *Service) unpackedBefore(ctx context.Context, a *App) {
	if a.Source != SourceInstallerArchive {
		s.unpacked(ctx, a.ID, nil)
		return
	}
	var res UnpackResult
	err := s.runJob(ctx, "installers", scanLimit, []string{"installers", "--files-root", a.FilesRoot()}, &res, nil)
	if err != nil {
		s.unpackFailed(ctx, a.ID, err)
		return
	}
	s.unpacked(ctx, a.ID, &res)
}

// unpackFailed records a failed unpack: the app is failed with its code,
// unless vosd stops or the drive went, when it stays unpacking for the
// next start or the drive's return.
func (s *Service) unpackFailed(ctx context.Context, id string, err error) {
	code := refusedCode(err)
	log.Printf("apps: %s: unpacking: %v", id, err)
	if ctx.Err() != nil || code == CodeNotConnected || code == CodeFilesMissing {
		s.end(id)
		return
	}
	switch code {
	case ErrBadArchive, ErrNoSpace, ErrUDFDisc, ErrMultiPart:
	default:
		code = ErrUnpackFailed
	}
	s.mu.Lock()
	_, serr := s.change(func(r *Record) error {
		if x := r.Find(id); x != nil {
			x.State, x.Error = StateFailed, code
		}
		return nil
	})
	s.mu.Unlock()
	if serr != nil {
		log.Printf("apps: %s: %v", id, serr)
	}
	s.end(id)
}

// unpacked records an unpack's result (nil: not known, the archive was
// gone): a portable app is ready and scanned; a setup's is ready in phase
// install with the installers found, its files then checked, or failed
// with no-installer.
func (s *Service) unpacked(ctx context.Context, id string, res *UnpackResult) {
	scan, verify := false, false
	s.mu.Lock()
	_, err := s.change(func(r *Record) error {
		x := r.Find(id)
		if x == nil {
			return nil
		}
		if res != nil {
			if x.Split() {
				x.FilesUsed = max(res.Bytes, 0)
			} else {
				x.Used = max(res.Bytes, 0)
			}
		}
		x.State, x.Error = StateReady, ""
		if x.Source != SourceInstallerArchive {
			scan = true
			return nil
		}
		var list []string
		if res != nil {
			list = CleanInstallers(res.Installers)
		}
		if len(list) == 0 {
			x.State, x.Error, x.Installer, x.Installers = StateFailed, ErrNoInstaller, "", []string{}
			return nil
		}
		x.Phase, x.Installers, x.Installer = PhaseInstall, list, list[0]
		x.Checked, x.Damaged = CheckedNone, []string{}
		verify = true
		return nil
	})
	if st := s.states[id]; st != nil && err == nil {
		switch {
		case scan:
			st.op, st.job = "scan", &Job{Kind: "scan"}
		case verify:
			st.op, st.job = "verify", &Job{Kind: "verify"}
		}
	}
	s.mu.Unlock()
	if err != nil {
		log.Printf("apps: %s: %v", id, err)
	}
	switch {
	case err != nil || !scan && !verify:
		s.end(id)
	case verify:
		s.changed()
		s.verifyApp(ctx, id)
	default:
		s.changed()
		s.scanReady(ctx, id)
	}
}

// CleanInstallers keeps, in their order, the installers an unpack of a
// setup's archive reported that the record takes: in setup/, at most
// MaxSetupDepth deep, a path cmd takes, once case aside, at most
// MaxInstallers and MaxInstallersBytes.
func CleanInstallers(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range list {
		if !strings.HasPrefix(p, setupDir+"/") || strings.Count(p, "/")+1 > MaxSetupDepth ||
			CheckInstallerPath(p) != nil || seen[foldKey(p)] {
			continue
		}
		seen[foldKey(p)] = true
		out = append(out, p)
	}
	return capInstallers(out)
}

// resume unpacks again an archive whose unpack vosd's stop cut short, or whose
// drive was not there: the command starts over, and an archive gone from a
// drive that is there was unpacked. It checks the files of each app whose
// check is due (verifyDue) the same way, and downloads on each ready-made
// setup being added whose download did not fail. sweep runs it at start
// and whenever the connected drives change.
func (s *Service) resume() {
	s.mu.Lock()
	r, err := s.load()
	var ids, checks, fetches []string
	if err == nil {
		for _, a := range r.Apps {
			// A ready-made setup whose download did not fail goes on.
			if ad := a.Adding; ad != nil && ad.Ready != "" && (s.states[a.ID] == nil || s.states[a.ID].fetchErr == "") && s.begin(a.ID, "fetch") {
				s.states[a.ID].job = &Job{Kind: "fetch"}
				fetches = append(fetches, a.ID)
				continue
			}
			switch {
			case a.State == StateUnpacking && s.begin(a.ID, "unpack"):
				s.states[a.ID].job = &Job{Kind: "unpack"}
				ids = append(ids, a.ID)
			case verifyDue(a) && s.beginVerify(a.ID):
				checks = append(checks, a.ID)
			}
		}
	}
	s.mu.Unlock()
	if len(checks)+len(fetches) > 0 {
		s.changed()
	}
	for _, id := range fetches {
		s.background(func(ctx context.Context) { s.fetchSetup(ctx, id) })
	}
	for _, id := range ids {
		s.background(func(ctx context.Context) { s.unpackThenScan(ctx, id) })
	}
	for _, id := range checks {
		s.background(func(ctx context.Context) { s.verifyApp(ctx, id) })
	}
}

// repair mends, at start, each app an add cut short: vosd recorded it and
// stopped before its root was made. One whose root is not on its drive
// (which is there) never got its 201 and goes; one whose root lacks
// .vaporos/start or its marker gets them again.
func (s *Service) repair() {
	s.mu.Lock()
	r, err := s.load()
	var list []*App
	if err == nil {
		for _, a := range r.Apps {
			if a.State == StateReceiving && s.begin(a.ID, "add") {
				list = append(list, a.Clone())
			}
		}
	}
	s.mu.Unlock()
	ms, err := s.mounts()
	for _, a := range list {
		if err != nil || !s.repairOne(ms, a) {
			s.end(a.ID)
		}
	}
	if err == nil {
		s.repairAdding(ms)
	}
}

// repairOne mends a (its op "add" held) and reports whether it removed
// it: with both its roots' drives there, a root that is missing means the
// add never got its 201; otherwise the start file and markers are made
// again.
func (s *Service) repairOne(ms []gamedrive.Mount, a *App) bool {
	type root struct {
		p    gamedrive.Place
		uuid string
	}
	var roots []root
	for _, f := range []func() (gamedrive.Place, error){a.Place, a.FilesPlace} {
		p, err := f()
		if err != nil {
			return false
		}
		roots = append(roots, root{p, a.UUID})
	}
	roots[1].uuid = a.FilesUUID
	if !a.Split() {
		roots = roots[:1]
	}
	for _, r := range roots {
		if _, err := gamedrive.OnDrive(ms, r.p, r.uuid); err != nil {
			return false // its drive is away: nothing is known
		}
	}
	for _, r := range roots {
		err := gamerfs.StatDir(r.p.Base, r.p.Rel)
		if errors.Is(err, fs.ErrNotExist) {
			log.Printf("apps: %s: its folder on %s was never made; removing it", a.ID, r.p.Name)
			s.mu.Lock()
			s.states[a.ID].op = ""
			s.mu.Unlock()
			if err := s.remove(a.ID); err != nil {
				log.Printf("apps: %s: %v", a.ID, err)
				return false
			}
			return true
		} else if err != nil {
			return false
		}
	}
	p := roots[0].p
	_, serr := fileSize(p.Base, path.Join(p.Rel, StartRel))
	_, lerr := Locate(ms, a)
	_, ferr := LocateFiles(ms, a)
	if serr != nil || lerr != nil || ferr != nil {
		log.Printf("apps: %s: making the rest of its folders again", a.ID)
		if err := s.makeRoot(a); err != nil {
			log.Printf("apps: %s: %v", a.ID, err)
		}
	}
	return false
}

// scanReady scans an app whose files just became ready.
func (s *Service) scanReady(ctx context.Context, id string) {
	if _, err := s.scanAndPick(ctx, id, scanPortable); err != nil {
		log.Printf("apps: %s: scanning: %v", id, err)
	}
}
