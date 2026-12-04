package userapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"slices"
	"syscall"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
)

// AddRequest is POST /apps's body.
type AddRequest struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Disk      string `json:"disk"`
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
	if req.Source == SourceInstaller && inst == "" {
		var ok bool
		if inst, ok = DefaultInstaller(files); !ok {
			return nil, badRequest("say which file is the installer")
		}
	}
	if err := CheckFiles(req.Source, files, inst); err != nil {
		return nil, badRequest("%v", err)
	}
	disk := gamedrive.Normalize(req.Disk)
	if disk == "" || !s.placeOK(disk) {
		return nil, badRequest("%q is no drive apps can go on", req.Disk)
	}
	var total int64
	for _, f := range files {
		total += f.Size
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
		receiving := 0
		var lack int64
		for _, x := range r.Apps {
			if x.State != StateReceiving {
				continue
			}
			receiving++
			if x.Disk == disk {
				lack += s.lackLocked(x)
			}
		}
		if receiving >= maxReceiving {
			return refuse(409, "too-many")
		}
		if !readSteamJSON().Proton {
			return refuse(409, "no-proton")
		}
		uuid, why := s.judge(ms, disk)
		if why != "" {
			return refuse(409, "drive")
		}
		f, err := Folder(disk)
		if err != nil {
			return refuse(409, "drive")
		}
		free, err := s.free(f.Base)
		if err != nil {
			return refuse(409, "drive")
		}
		room := max(int64(min(free, 1<<62))-Reserve(f.System), 0)
		if need := total + lack; need > room {
			return &apiError{507, map[string]any{"code": ErrNoSpace, "need": need, "free": room}}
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
		if req.Source == SourceInstaller {
			phase = PhaseInstall
		} else {
			inst = ""
		}
		a = &App{ID: id, Key: key, Name: name, Kind: KindWindows, Source: req.Source, Disk: disk, UUID: uuid,
			Files: files, Installer: inst, State: StateReceiving, Phase: phase, Args: []string{},
			Candidates: []Candidate{}, Created: Timestamp(s.now())}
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

// lackLocked is what x still lacks of its files. Under s.mu.
func (s *Service) lackLocked(x *App) int64 {
	var lack int64
	st := s.states[x.ID]
	for i, f := range x.Files {
		var got int64
		if st != nil && i < len(st.received) {
			got = st.received[i]
		}
		lack += max(f.Size-got, 0)
	}
	return lack
}

// makeRoot makes a's root as vapor's: the root 0700, the folders above
// and in it 0755, files/ with each upload's folder and each empty file
// complete, .vaporos/start and on a game drive the marker.
func (s *Service) makeRoot(a *App) error {
	p, err := a.Place()
	if err != nil {
		return err
	}
	if err := gamerfs.MkdirAll(p.Base, path.Dir(p.Rel), 0o755, s.uid, s.gid); err != nil {
		return err
	}
	if err := gamerfs.MkdirAll(p.Base, p.Rel, 0o700, s.uid, s.gid); err != nil {
		return err
	}
	if err := gamerfs.MkdirAll(p.Base, path.Join(p.Rel, filesDir), 0o755, s.uid, s.gid); err != nil {
		return err
	}
	for _, f := range a.Files {
		rel := filesRel(p, f.Path)
		if err := gamerfs.MkdirAll(p.Base, path.Dir(rel), 0o755, s.uid, s.gid); err != nil {
			return err
		}
		if f.Size == 0 {
			if err := gamerfs.WriteFile(p.Base, rel, nil, 0o644, s.uid, s.gid, gamerfs.DirPerm(0o755)); err != nil {
				return err
			}
		}
	}
	if err := gamerfs.WriteFile(p.Base, path.Join(p.Rel, StartRel), nil, 0o644, s.uid, s.gid, gamerfs.DirPerm(0o755)); err != nil {
		return err
	}
	if !p.System {
		return gamedrive.WriteMarker(p, a.UUID, s.uid, s.gid)
	}
	return nil
}

// Chunk writes body at offset into file n of app id (docs/CONTRACTS.md
// "Apps", Uploads) and answers what that file has received.
func (s *Service) Chunk(id string, n int, offset int64, body io.Reader) (int64, error) {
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
	if n < 0 || n >= len(a.Files) {
		s.mu.Unlock()
		return 0, &apiError{404, map[string]any{"error": "no such file"}}
	}
	size := a.Files[n].Size
	if a.State != StateReceiving {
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
	case "add":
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
	case "finish", "add":
		return 0, refuse(409, "busy")
	}
	got, err := s.received(id, n)
	if err != nil {
		return 0, err
	}
	if got == size && size > 0 {
		// Every byte is there: a rename that failed, or vosd stopping
		// before it, is done now.
		if err := s.completeAt(a, n); isRefusal(err, "incomplete") {
			// What was kept is not what the drive holds: ask it again.
			s.mu.Lock()
			st.received = nil
			s.mu.Unlock()
			if got, err = s.received(id, n); err != nil {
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
	if _, err := Locate(ms, a); err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return 0, refuse(409, code)
		}
		return 0, err
	}
	p, err := a.Place()
	if err != nil {
		return 0, err
	}
	final := filesRel(p, a.Files[n].Path)
	part := final + partSuffix
	// A complete file is never opened again as a new part and written over.
	if done, err := fileSize(p.Base, final); err == nil && done == size {
		s.setReceived(id, n, size)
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
			if err := s.completeAt(a, n); err != nil {
				return 0, err
			}
		}
		s.setReceived(id, n, have)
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
	s.setReceived(id, n, now)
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

// received is what file n of app id has, read from the drive the first
// time.
func (s *Service) received(id string, n int) (int64, error) {
	s.mu.Lock()
	r, err := s.load()
	if err != nil {
		s.mu.Unlock()
		return 0, err
	}
	a := r.Find(id)
	st := s.state(id)
	if a == nil || n >= len(a.Files) {
		s.mu.Unlock()
		return 0, &apiError{410, map[string]any{"error": "this app was removed"}}
	}
	if st.received != nil && len(st.received) == len(a.Files) {
		got := st.received[n]
		s.mu.Unlock()
		return got, nil
	}
	a = a.Clone()
	s.mu.Unlock()
	ms, err := s.mounts()
	if err != nil {
		return 0, err
	}
	rec, err := s.readReceived(a, ms)
	if err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return 0, refuse(409, code)
		}
		return 0, err
	}
	s.mu.Lock()
	st.received = rec
	s.mu.Unlock()
	return rec[n], nil
}

// completeAt makes file n of a complete on the drive (completePart), after
// the place's judgement.
func (s *Service) completeAt(a *App, n int) error {
	ms, err := s.mounts()
	if err != nil {
		return err
	}
	if _, err := Locate(ms, a); err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return refuse(409, code)
		}
		return err
	}
	p, err := a.Place()
	if err != nil {
		return err
	}
	return completePart(p, a.Files[n])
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

func (s *Service) setReceived(id string, n int, got int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.states[id]; st != nil && n < len(st.received) {
		st.received[n] = got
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
	if err := s.complete(id, a, st); err != nil {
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
		if x.Source == SourceZip {
			x.State = StateUnpacking
		}
		if x.ScannedAt == "" {
			// used is the uploads' bytes until a scan counts them all.
			x.Used = 0
			for _, f := range x.Files {
				x.Used += f.Size
			}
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
	switch out.Source {
	case SourceZip:
		st.op, st.job = "unpack", &Job{Kind: "unpack"}
	case SourceExe, SourceFolder:
		st.op, st.job = "scan", &Job{Kind: "scan"}
	default:
		st.op = ""
	}
	s.mu.Unlock()
	s.changed()
	switch out.Source {
	case SourceZip:
		s.background(func(ctx context.Context) { s.unpackThenScan(ctx, id) })
	case SourceExe, SourceFolder:
		s.background(func(ctx context.Context) { s.scanReady(ctx, id) })
	}
	return out, nil
}

// complete is Finish's check, with no chunk running (st.up held): every
// file of a has all its bytes, and is at its path on the drive.
func (s *Service) complete(id string, a *App, st *appState) error {
	st.up.Lock()
	defer st.up.Unlock()
	for i := range a.Files {
		got, err := s.received(id, i)
		if err != nil {
			return err
		}
		if got < a.Files[i].Size {
			return refuse(409, "incomplete")
		}
	}
	ms, err := s.mounts()
	if err != nil {
		return err
	}
	if _, err := Locate(ms, a); err != nil {
		if code := gamedrive.CodeOf(err); code == CodeNotConnected || code == CodeFilesMissing {
			return refuse(409, code)
		}
		return err
	}
	p, err := a.Place()
	if err != nil {
		return err
	}
	for _, f := range a.Files {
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

// unpackThenScan unpacks a zip app (its op is "unpack") and then scans
// it; a failed unpack leaves the app failed.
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
	// zip is missing too: the unpack waits for the drive.
	ms, err := s.mounts()
	if err == nil {
		_, err = Locate(ms, a)
	}
	if err != nil {
		log.Printf("apps: %s: the unpack waits for its drive: %v", id, err)
		s.end(id) // stays unpacking: resume runs it once the drive is back
		return
	}
	if p, perr := a.Place(); perr == nil {
		if _, zerr := fileSize(p.Base, filesRel(p, a.Files[0].Path)); errors.Is(zerr, fs.ErrNotExist) {
			// The command deletes the zip last: this one was unpacked.
			s.unpacked(ctx, id)
			return
		}
	}
	progress := func(line []byte) {
		var p UnpackProgress
		if json.Unmarshal(line, &p) != nil {
			return
		}
		s.mu.Lock()
		if st := s.states[id]; st != nil && st.job != nil {
			b, t := p.Bytes, p.Total
			st.job.Bytes, st.job.Total = &b, &t
		}
		tell := s.now().Sub(s.tellAt) >= progressGap
		if tell {
			s.tellAt = s.now()
		}
		s.mu.Unlock()
		if tell {
			s.changed()
		}
	}
	err = s.runJob(ctx, "unpack", unpackLimit, []string{"unpack", "--root", a.Root(), "--zip", a.Files[0].Path}, nil, progress)
	if err != nil {
		code := refusedCode(err)
		log.Printf("apps: %s: unpacking: %v", id, err)
		if ctx.Err() != nil || code == CodeNotConnected || code == CodeFilesMissing {
			// vosd stops, or the drive went: it stays unpacking, and the
			// next start or the drive's return unpacks again.
			s.end(id)
			return
		}
		if code != ErrBadArchive && code != ErrNoSpace {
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
		return
	}
	s.unpacked(ctx, id)
}

// unpacked makes a zip app ready and scans it.
func (s *Service) unpacked(ctx context.Context, id string) {
	s.mu.Lock()
	_, err := s.change(func(r *Record) error {
		if x := r.Find(id); x != nil {
			x.State, x.Error = StateReady, ""
		}
		return nil
	})
	if st := s.states[id]; st != nil {
		st.op, st.job = "scan", &Job{Kind: "scan"}
	}
	s.mu.Unlock()
	if err != nil {
		log.Printf("apps: %s: %v", id, err)
	}
	s.changed()
	s.scanReady(ctx, id)
}

// resume unpacks again a zip whose unpack vosd's stop cut short, or whose
// drive was not there: the command starts over, and a zip gone from a
// drive that is there was unpacked. sweep runs it at start and whenever
// the connected drives change.
func (s *Service) resume() {
	s.mu.Lock()
	r, err := s.load()
	var ids []string
	if err == nil {
		for _, a := range r.Apps {
			if a.State == StateUnpacking && s.begin(a.ID, "unpack") {
				s.states[a.ID].job = &Job{Kind: "unpack"}
				ids = append(ids, a.ID)
			}
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.background(func(ctx context.Context) { s.unpackThenScan(ctx, id) })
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
	if len(list) == 0 {
		return
	}
	ms, err := s.mounts()
	for _, a := range list {
		if err != nil || !s.repairOne(ms, a) {
			s.end(a.ID)
		}
	}
}

// repairOne mends a (its op "add" held) and reports whether it removed it.
func (s *Service) repairOne(ms []gamedrive.Mount, a *App) bool {
	p, err := a.Place()
	if err != nil {
		return false
	}
	if _, err := gamedrive.OnDrive(ms, p, a.UUID); err != nil {
		return false // its drive is away: nothing is known
	}
	if err := gamerfs.StatDir(p.Base, p.Rel); errors.Is(err, fs.ErrNotExist) {
		log.Printf("apps: %s: its folder was never made; removing it", a.ID)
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
	_, serr := fileSize(p.Base, path.Join(p.Rel, StartRel))
	_, lerr := Locate(ms, a)
	if serr != nil || lerr != nil {
		log.Printf("apps: %s: making the rest of its folder again", a.ID)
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
