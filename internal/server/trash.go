package server

import (
	"audio2note/internal/config"
	"audio2note/internal/plaud"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Deleting happens in two steps, as in Plaud. Trashing hides a recording but
// keeps its jobs, so restoring brings its note and transcript back with it.
// Only deleting it from the trash erases them.

func (j Job) covers(ids []string) bool {
	return slices.ContainsFunc(j.Recordings, func(r Recording) bool { return slices.Contains(ids, r.ID) })
}

// trashRecordings moves recordings to Plaud's trash.
func (s *Server) trashRecordings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RecordingIDs []string `json:"recordingIds"`
		// TrashNoteOf is the job whose note goes to the vault's .trash folder.
		// Leave it out to keep the note.
		TrashNoteOf string `json:"trashNoteOf"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ids := req.RecordingIDs
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "Choose at least one recording.")
		return
	}
	plaudIDs := make([]plaud.ID, len(ids))
	for i, id := range ids {
		if _, ok, err := s.store.recording(id); err != nil || !ok {
			fail(w, errors.Join(err, errNotFound))
			return
		}
		plaudIDs[i] = plaud.ID(id)
	}
	if err := s.reserve(ids); err != nil {
		fail(w, err)
		return
	}
	defer s.release(ids)

	// The note goes first because it can be put back if Plaud then refuses.
	undo := func() {}
	if id := req.TrashNoteOf; id != "" {
		j, err := s.job(id)
		if err != nil || !j.covers(ids) {
			fail(w, errors.Join(err, errNotFound))
			return
		}
		trashed, err := trashNote(j.NotePath)
		if err == nil && trashed != "" {
			undo = func() { s.restoreNote(id) }
			_, err = s.update(id, func(j *Job) error { j.TrashedNote = trashed; return nil })
		}
		if err != nil {
			log.Printf("trash note: %v", err)
			writeError(w, http.StatusInternalServerError, "vault", "Couldn't move the note, so nothing was deleted.")
			return
		}
	}
	client, err := s.cfg.NewPlaud()
	if err == nil {
		err = client.TrashFiles(r.Context(), plaudIDs)
	}
	if err != nil {
		undo()
		s.failPlaud(w, r, err, "Plaud couldn't delete this. Try again in a moment.")
		return
	}
	// Forgotten until Plaud lists them again, so no job can start on them.
	if err := s.store.forgetRecordings(ids); err != nil {
		fail(w, err)
		return
	}
	s.forgetLibrary()
	s.tell("trashed", ids)
	writeJSON(w, http.StatusOK, map[string]any{"recordingIds": ids})
}

type trashView struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	TrashedAt  time.Time       `json:"trashedAt"`
	Recordings []recordingView `json:"recordings"`
}

func (s *Server) getTrash(w http.ResponseWriter, r *http.Request) {
	client, err := s.cfg.NewPlaud()
	var items []plaud.TrashItem
	if err == nil {
		items, err = client.ListTrash(r.Context())
	}
	if err != nil {
		s.failPlaud(w, r, err, "Couldn't get the trash from Plaud.")
		return
	}
	views := make([]trashView, len(items))
	for i, it := range items {
		views[i] = trashView{ID: it.NodeID, Name: it.Name, TrashedAt: it.TrashedAt, Recordings: s.views(toRecordings(it.Files))}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": views})
}

func (s *Server) postRestore(w http.ResponseWriter, r *http.Request) {
	s.changeTrash(w, r, "Plaud couldn't restore this. Try again in a moment.", plaud.Client.RestoreTrash, func(ids []string) error {
		s.mu.Lock()
		jobs := slices.Clone(s.jobs)
		s.mu.Unlock()
		for _, j := range jobs {
			if j.TrashedNote != "" && j.covers(ids) {
				s.restoreNote(j.ID)
			}
		}
		s.tell("restored", ids)
		return nil
	})
}

func (s *Server) deleteForever(w http.ResponseWriter, r *http.Request) {
	s.changeTrash(w, r, "Plaud couldn't delete this. Try again in a moment.", plaud.Client.DeleteTrash, s.erase)
}

// changeTrash restores or deletes one trash item, then runs after with the
// recordings it held. The item is looked up again so that only what is in the
// trash right now can be deleted.
func (s *Server) changeTrash(w http.ResponseWriter, r *http.Request, message string,
	change func(plaud.Client, context.Context, plaud.TrashItem) error, after func(ids []string) error,
) {
	client, err := s.cfg.NewPlaud()
	var items []plaud.TrashItem
	if err == nil {
		items, err = client.ListTrash(r.Context())
	}
	if err != nil {
		s.failPlaud(w, r, err, message)
		return
	}
	i := slices.IndexFunc(items, func(it plaud.TrashItem) bool { return it.NodeID == r.PathValue("id") })
	if i < 0 {
		writeError(w, http.StatusNotFound, "not_found", "This isn't in the trash anymore.")
		return
	}
	ids := make([]string, len(items[i].Files))
	for k, f := range items[i].Files {
		ids[k] = string(f.ID)
	}
	if err := s.reserve(ids); err != nil {
		fail(w, err)
		return
	}
	defer s.release(ids)
	if err := change(client, r.Context(), items[i]); err != nil {
		s.failPlaud(w, r, err, message)
		return
	}
	s.forgetLibrary()
	if err := after(ids); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"recordingIds": ids})
}

// erase deletes the jobs and transcripts of recordings that no longer exist. A
// job made from several recordings goes once the last of them does.
func (s *Server) erase(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []Job
	for _, j := range s.jobs {
		if !j.covers(ids) {
			kept = append(kept, j)
			continue
		}
		j.Erased = slices.Clone(j.Erased)
		left := false
		for _, r := range j.Recordings {
			if slices.Contains(ids, r.ID) && !slices.Contains(j.Erased, r.ID) {
				j.Erased = append(j.Erased, r.ID)
			}
			left = left || !slices.Contains(j.Erased, r.ID)
		}
		if left {
			if err := s.store.saveJob(j); err != nil {
				return err
			}
			kept = append(kept, j)
			continue
		}
		if err := os.RemoveAll(s.jobDir(j.ID)); err != nil {
			return err
		}
		if err := s.store.deleteJob(j.ID); err != nil {
			return err
		}
	}
	s.jobs = kept
	return nil
}

// reserve claims recordings while they are moved or deleted, so no job can
// start on them meanwhile.
func (s *Server) reserve(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if !j.covers(ids) {
			continue
		}
		if !j.State.finished() {
			return fmt.Errorf("%w: this is still being processed, so cancel it first", errConflict)
		}
		if j.ID == s.runningID {
			return fmt.Errorf("%w: this is still finishing up, so try again in a moment", errConflict)
		}
	}
	if slices.ContainsFunc(ids, func(id string) bool { return s.reserved[id] }) {
		return fmt.Errorf("%w: this is already being moved or deleted", errConflict)
	}
	for _, id := range ids {
		s.reserved[id] = true
	}
	return nil
}

func (s *Server) release(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		delete(s.reserved, id)
	}
}

// isReserved reports whether any of the recordings is reserved. Callers hold s.mu.
func (s *Server) isReserved(recs []Recording) bool {
	return slices.ContainsFunc(recs, func(r Recording) bool { return s.reserved[r.ID] })
}

func (s *Server) tell(name string, recordingIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publish(event{name, map[string]any{"recordingIds": recordingIDs}})
}

// trashNote moves a note to the vault's .trash folder, which is where Obsidian
// itself puts deleted notes, and returns its new vault-relative path. That is
// empty if the note was already gone.
func trashNote(notePath string) (string, error) {
	cfg, err := config.Effective()
	if err != nil {
		return "", err
	}
	if err := checkVault(cfg.ObsidianVault); err != nil {
		return "", err
	}
	from := filepath.Join(cfg.ObsidianVault, notePath)
	if _, ok := insideVault(cfg.ObsidianVault, from); notePath == "" || !ok {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Join(cfg.ObsidianVault, ".trash"), 0o755); err != nil {
		return "", err
	}
	name := strings.TrimSuffix(filepath.Base(from), ".md")
	to := filepath.Join(".trash", name+".md")
	for n := 1; ; n++ {
		_, err := os.Lstat(filepath.Join(cfg.ObsidianVault, to))
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		to = filepath.Join(".trash", fmt.Sprintf("%s %d.md", name, n))
	}
	return to, os.Rename(from, filepath.Join(cfg.ObsidianVault, to))
}

// restoreNote puts a job's trashed note back, unless it is no longer in .trash
// or something else has taken its place.
func (s *Server) restoreNote(id string) {
	_, err := s.update(id, func(j *Job) error {
		cfg, err := config.Effective()
		if err != nil {
			return err
		}
		from, to := filepath.Join(cfg.ObsidianVault, j.TrashedNote), filepath.Join(cfg.ObsidianVault, j.NotePath)
		if _, ok := insideVault(cfg.ObsidianVault, from); !ok {
			return errors.New("it isn't in .trash anymore")
		}
		if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s already exists", j.NotePath)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		j.TrashedNote = ""
		return os.Rename(from, to)
	})
	if err != nil {
		log.Printf("restore note of job %s: %v", id, err)
	}
}
