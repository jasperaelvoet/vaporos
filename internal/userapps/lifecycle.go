package userapps

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jasperaelvoet/vaporos/internal/gamedrive"
	"github.com/jasperaelvoet/vaporos/internal/gamerfs"
)

// Why a scan runs, which says what it may change besides the candidates.
type scanMode int

const (
	scanPortable scanMode = iota // a portable app's upload finished
	scanInstall                  // an install run ended
	scanAgain                    // a person asked (POST /apps/{id}/scan)
)

// scanAndPick scans app id, whose op the caller holds ("scan"), records
// what it found and ends the op. It answers the app as recorded.
func (s *Service) scanAndPick(ctx context.Context, id string, mode scanMode) (*App, error) {
	defer s.end(id)
	s.mu.Lock()
	r, err := s.load()
	var a *App
	if err == nil {
		if x := r.Find(id); x != nil {
			a = x.Clone()
		}
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, &apiError{404, map[string]any{"error": "no such app"}}
	}
	// The time the scan began: an install run that starts during the scan
	// touches its marker after it, so the watch scans that run's end too.
	started := Timestamp(s.now())
	res, serr := s.scanApp(ctx, a)
	if serr != nil {
		log.Printf("apps: %s: scanning: %v", id, serr)
		if ctx.Err() != nil {
			return nil, serr
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out *App
	record := func(res *ScanResult) error {
		_, err := s.change(func(r *Record) error {
			x := r.Find(id)
			if x == nil {
				return &apiError{404, map[string]any{"error": "no such app"}}
			}
			applyScan(x, res, started, mode)
			out = x.Clone()
			return nil
		})
		return err
	}
	err = record(res)
	if errors.Is(err, ErrTooLarge) && res != nil {
		// The candidates do not fit: the scan counts as failed, so its
		// outcome is still recorded and the watch does not scan again.
		log.Printf("apps: %s: its scan's result does not fit in apps.json", id)
		err = record(nil)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// applyScan records a scan's result in x (res nil: the scan failed) and
// picks a program when that is unambiguous (docs/CONTRACTS.md "Apps",
// Scan and End of an install run).
func applyScan(x *App, res *ScanResult, now string, mode scanMode) {
	x.ScannedAt = now
	if mode == scanInstall {
		x.InstalledAt = now
	}
	if res == nil {
		x.Error = ErrScanFailed
		if mode == scanInstall {
			// The installer ran: the card asks, and Look again works.
			x.Phase = PhasePlay
		}
		return
	}
	var found []ScanCandidate
	x.Candidates = []Candidate{}
	budget := MaxCandidateBytes
	for _, c := range res.Candidates {
		c.Args = nonNil(c.Args)
		if c.Candidate.validate(x.Installs()) != nil || len(x.Candidates) == MaxCandidates {
			continue
		}
		b, err := json.Marshal(c.Candidate)
		if err != nil || len(b) > budget {
			continue
		}
		budget -= len(b)
		found = append(found, c)
		x.Candidates = append(x.Candidates, c.Candidate)
	}
	if res.Used != nil && *res.Used >= 0 {
		x.Used = *res.Used
	}
	x.Error = ""
	if len(found) == 0 {
		x.Error = ErrNothingFound
	}
	pick := func(c Candidate) {
		x.Target, x.Workdir, x.Args = c.Target, c.Workdir, nonNil(c.Args)
	}
	switch mode {
	case scanInstall:
		if len(found) == 0 {
			return // stays in install: the tile's next start runs the installer again
		}
		x.Phase = PhasePlay
		kept := slices.ContainsFunc(x.Candidates, func(c Candidate) bool { return c.Target == x.Target })
		if kept && containsPath(x.Added, x.Installer) {
			// A setup added later ran: the program picked before stays.
			return
		}
		if c, ok := AutoPick(found, true); ok {
			pick(c)
		} else if !kept {
			x.Target, x.Workdir, x.Args = "", "", []string{}
		}
	case scanPortable:
		if c, ok := AutoPick(found, false); ok && x.Target == "" {
			pick(c)
		}
	case scanAgain:
		if x.Target == "" && x.Phase == PhasePlay {
			if c, ok := AutoPick(found, x.Installs()); ok {
				pick(c)
			}
		}
	}
}

// watchInstalls scans each app in phase install whose install run ended:
// its .vaporos/installing is newer than its last scan and its tile no
// longer runs.
func (s *Service) watchInstalls() {
	s.mu.Lock()
	r, err := s.load()
	var list []*App
	if err == nil {
		for _, a := range r.Apps {
			if a.State == StateReady && a.Phase == PhaseInstall && (s.states[a.ID] == nil || s.states[a.ID].op == "") {
				list = append(list, a.Clone())
			}
		}
	}
	s.mu.Unlock()
	if len(list) == 0 {
		return
	}
	ms, err := s.mounts()
	if err != nil {
		return
	}
	var prep *prepared
	var running []uint64
	looked := false
	for _, a := range list {
		if _, err := Locate(ms, a); err != nil {
			continue
		}
		p, _ := a.Place()
		mt, err := modTime(p.Base, path.Join(p.Rel, InstallingRel))
		if err != nil {
			continue
		}
		var scanned time.Time
		if a.ScannedAt != "" {
			scanned, _ = time.Parse(time.RFC3339, a.ScannedAt)
		}
		if !mt.Truncate(time.Second).After(scanned) {
			continue
		}
		// The hook touches the marker before it execs Steam's reaper: a
		// look in between would scan before the installer ran.
		if s.now().Sub(mt) < installGrace {
			continue
		}
		// A scan of this run whose result could not be saved is tried
		// again only after rescanAfter, not on every tick.
		s.mu.Lock()
		st := s.states[a.ID]
		skip := st != nil && st.tried.Equal(mt) && s.now().Sub(st.triedAt) < rescanAfter
		s.mu.Unlock()
		if skip {
			continue
		}
		if !looked {
			prep, running, looked = readPrepared(), s.runningApps(), true
		}
		if runs(a.Key, prep, running) {
			continue
		}
		s.mu.Lock()
		ok := s.begin(a.ID, "scan")
		if ok {
			st := s.states[a.ID]
			st.job = &Job{Kind: "scan"}
			st.tried, st.triedAt = mt, s.now()
		}
		s.mu.Unlock()
		if !ok {
			continue
		}
		s.changed()
		id := a.ID
		s.background(func(ctx context.Context) {
			if _, err := s.scanAndPick(ctx, id, scanInstall); err != nil {
				log.Printf("apps: %s: after its install run: %v", id, err)
			}
		})
	}
}

func modTime(base, rel string) (time.Time, error) {
	f, err := gamerfs.Open(base, rel)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return time.Time{}, err
	}
	return fi.ModTime(), nil
}

// Remove removes app id (DELETE /apps/{id}): refused while its tile runs
// or another change of it runs, except a check of its files, which it
// stops.
func (s *Service) Remove(id string) error {
	prep, running := readPrepared(), s.runningApps()
	var st *appState
	for stopped := false; ; stopped = true {
		s.mu.Lock()
		r, err := s.load()
		if err != nil {
			s.mu.Unlock()
			return err
		}
		a := r.Find(id)
		if a == nil {
			s.mu.Unlock()
			return &apiError{404, map[string]any{"error": "no such app"}}
		}
		if runs(a.Key, prep, running) {
			s.mu.Unlock()
			return refuse(409, "running")
		}
		if s.begin(id, "remove") {
			st = s.states[id]
			s.mu.Unlock()
			break
		}
		cur := s.states[id]
		if stopped || (cur.op != "verify" && cur.op != "fetch") || cur.stop == nil {
			s.mu.Unlock()
			return refuse(409, "busy")
		}
		stop, done := cur.stop, cur.done
		s.mu.Unlock()
		stop()
		select {
		case <-done:
		case <-time.After(removeWait):
		}
	}
	st.up.Lock() // a chunk under way ends first
	st.up.Unlock()
	if err := s.remove(id); err != nil {
		s.end(id)
		return err
	}
	return nil
}

// remove is removal's one write of apps.json (the app goes, its key is
// retired, its root becomes a leftover), then steam.json, then the root
// into the trash.
func (s *Service) remove(id string) error {
	s.mu.Lock()
	_, err := s.change(func(r *Record) error {
		if !r.Remove(id) {
			return &apiError{404, map[string]any{"error": "no such app"}}
		}
		return nil
	})
	if err == nil {
		delete(s.states, id)
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.changed()
	s.steam("an app was removed")
	if ms, err := s.mounts(); err == nil {
		s.clearLeftovers(ms)
	}
	return nil
}

// clearLeftovers moves each leftover root on a drive that is there with
// its UUID into the trash and purges it; a root that is gone just goes.
// On a game drive the root's marker must hold that UUID too: a folder
// whose marker is missing or another's is left alone, and the leftover
// goes.
func (s *Service) clearLeftovers(ms []gamedrive.Mount) {
	s.mu.Lock()
	r, err := s.load()
	var lefts []Leftover
	if err == nil {
		lefts = slices.Clone(r.Leftovers)
	}
	s.mu.Unlock()
	if len(lefts) == 0 {
		return
	}
	var done []Leftover
	for _, l := range lefts {
		p, err := PlaceFor(l.Disk, l.ID)
		if err != nil {
			done = append(done, l)
			continue
		}
		if !p.System {
			if _, err := gamedrive.OnDrive(ms, p, l.UUID); err != nil {
				continue
			}
			if err := gamerfs.StatDir(p.Base, p.Rel); errors.Is(err, fs.ErrNotExist) {
				done = append(done, l)
				continue
			}
			if _, err := gamedrive.Locate(ms, p, l.UUID); err != nil {
				log.Printf("apps: %s: its folder on %s is not this drive's (%v); left as it is", l.ID, p.Name, err)
				done = append(done, l)
				continue
			}
		}
		name := TrashName(l.ID, s.now())
		err = gamerfs.Rename(p.Base, p.Rel, name)
		switch {
		case err == nil:
			done = append(done, l)
			if f, ferr := Folder(l.Disk); ferr == nil {
				s.purge(f, name)
			}
		case errors.Is(err, fs.ErrNotExist):
			done = append(done, l)
		default:
			log.Printf("apps: %s: moving its folder into the trash: %v", l.ID, err)
		}
	}
	if len(done) == 0 {
		return
	}
	s.mu.Lock()
	_, err = s.change(func(r *Record) error {
		r.Leftovers = slices.DeleteFunc(r.Leftovers, func(l Leftover) bool { return slices.Contains(done, l) })
		return nil
	})
	s.mu.Unlock()
	if err != nil {
		log.Printf("apps: leftovers: %v", err)
	}
}

// purge deletes the trash folder name in folder as vapor, in the
// background, once at a time per folder.
func (s *Service) purge(folder gamedrive.Place, name string) {
	key := path.Join(folder.Dir(), name)
	s.mu.Lock()
	if s.purging == nil {
		s.purging = map[string]bool{}
	}
	if s.purging[key] {
		s.mu.Unlock()
		return
	}
	s.purging[key] = true
	s.mu.Unlock()
	s.background(func(ctx context.Context) {
		defer func() {
			s.mu.Lock()
			delete(s.purging, key)
			s.mu.Unlock()
		}()
		if err := s.purgeDir(ctx, folder, name); err != nil {
			log.Printf("apps: purging %s: %v", key, err)
		}
	})
}

// sweep, at start (force) and whenever the connected drives change,
// clears the leftovers, unpacks again what waited for its drive, purges every trash folder in their apps/ folders
// and moves into the trash each folder named like an id in the system
// drive's that apps.json names nowhere. A game drive's roots apps.json
// does not name stay: another VaporOS may keep its apps there.
func (s *Service) sweep(force bool) {
	ms, err := s.mounts()
	if err != nil {
		return
	}
	var folders []gamedrive.Place
	for _, p := range s.places(ms) {
		if f, err := Folder(p.Disk); err == nil && (f.System || p.Reason == "") {
			if _, err := gamedrive.DriveMount(ms, f); err == nil || f.System {
				folders = append(folders, f)
			}
		}
	}
	var keys []string
	for _, f := range folders {
		keys = append(keys, f.Disk)
	}
	key := strings.Join(keys, "\n")
	s.mu.Lock()
	if s.sweeping || (!force && key == s.drives) {
		s.mu.Unlock()
		return
	}
	s.drives, s.sweeping = key, true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.sweeping = false
		s.mu.Unlock()
	}()
	s.clearLeftovers(ms)
	s.resume()
	for _, f := range folders {
		names, err := gamerfs.ReadDirNames(f.Base, f.Rel, 0)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				log.Printf("apps: %s: %v", f.Dir(), err)
			}
			continue
		}
		for _, name := range names {
			if _, ok := ParseTrashName(name); ok {
				s.purge(f, name)
				continue
			}
			if f.System && ValidID(name) {
				s.orphan(f, name)
			}
		}
	}
}

// orphan moves the system drive's folder id into the trash when apps.json
// names it nowhere.
func (s *Service) orphan(f gamedrive.Place, id string) {
	s.mu.Lock()
	r, err := s.load()
	if err != nil || r.Find(id) != nil || slices.ContainsFunc(r.Leftovers, func(l Leftover) bool { return l.ID == id }) {
		s.mu.Unlock()
		return
	}
	name := TrashName(id, s.now())
	err = gamerfs.Rename(f.Base, path.Join(f.Rel, id), name)
	s.mu.Unlock()
	if err != nil {
		log.Printf("apps: %s: moving a folder no app has into the trash: %v", id, err)
		return
	}
	log.Printf("apps: %s: no app has this folder; it goes into the trash", id)
	s.purge(f, name)
}

// collect removes each app that received nothing for 7 days, and drops
// each setup being added that did (abandoned).
func (s *Service) collect() {
	s.mu.Lock()
	r, err := s.load()
	var list []*App
	if err == nil {
		for _, a := range r.Apps {
			if a.State == StateReceiving && (s.states[a.ID] == nil || s.states[a.ID].op == "") {
				list = append(list, a.Clone())
			}
		}
	}
	s.mu.Unlock()
	ms, err := s.mounts()
	if err != nil {
		return
	}
	for _, a := range list {
		if !s.abandoned(ms, a, a.Created, a.Files) {
			continue
		}
		log.Printf("apps: %s: nothing received for %v; removing it", a.ID, abandonAfter)
		if err := s.Remove(a.ID); err != nil {
			log.Printf("apps: %s: %v", a.ID, err)
		}
	}
	s.collectAdding(ms)
}

// abandoned reports whether an upload of a's (files, begun at created)
// received nothing for 7 days: the newest modification time of its files
// and parts, else its beginning. One whose files' drive is not there,
// whose files cannot be read or which has a chunk under way is not.
func (s *Service) abandoned(ms []gamedrive.Mount, a *App, created string, files []File) bool {
	newest, err := time.Parse(time.RFC3339, created)
	if err != nil {
		return false
	}
	if _, err := LocateFiles(ms, a); err != nil {
		return false
	}
	p, err := a.FilesPlace()
	if err != nil {
		return false
	}
	for _, f := range files {
		for _, rel := range []string{filesRel(p, f.Path), filesRel(p, f.Path) + partSuffix} {
			mt, err := modTime(p.Base, rel)
			switch {
			case err == nil && mt.After(newest):
				newest = mt
			case err != nil && !errors.Is(err, fs.ErrNotExist):
				return false
			}
		}
	}
	if s.now().Sub(newest) < abandonAfter {
		return false
	}
	// A chunk under way is no abandoned upload: the next look decides.
	s.mu.Lock()
	st := s.states[a.ID]
	s.mu.Unlock()
	if st != nil {
		if !st.up.TryLock() {
			return false
		}
		st.up.Unlock()
	}
	return true
}
