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
	"time"
)

// Deleting happens in two steps, as in Plaud. Trashing hides a recording but
// keeps its jobs, so restoring brings its transcript back with it.
// Only deleting it from the trash erases them. audio.go has the opposite: it
// deletes a recording from Plaud and keeps its jobs.

func (j Job) covers(ids []string) bool {
	return slices.ContainsFunc(j.Recordings, func(r Recording) bool { return slices.Contains(ids, r.ID) })
}

// trashRecordings moves recordings to Plaud's trash. Ones whose audio is
// already gone from Plaud can't be restored, so they are erased right away.
func (s *Server) trashRecordings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RecordingIDs []string `json:"recordingIds"`
		// DeleteNoteOf is the job whose note is deleted from the vault, for
		// good. Leave it out to keep the note.
		DeleteNoteOf string `json:"deleteNoteOf"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ids := req.RecordingIDs
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "Choose at least one recording.")
		return
	}
	var gone []string // no longer in Plaud, so there is nothing to trash
	var plaudIDs []plaud.ID
	for _, id := range ids {
		if s.audioGone(id) {
			gone = append(gone, id)
			continue
		}
		if _, ok, err := s.store.recording(id); err != nil || !ok {
			fail(w, errors.Join(err, errNotFound))
			return
		}
		plaudIDs = append(plaudIDs, plaud.ID(id))
	}
	if err := s.reserve(ids); err != nil {
		fail(w, err)
		return
	}
	defer s.release(ids)

	var notePath string
	if id := req.DeleteNoteOf; id != "" {
		j, err := s.job(id)
		if err != nil || !j.covers(ids) {
			fail(w, errors.Join(err, errNotFound))
			return
		}
		notePath = j.NotePath
	}
	if len(plaudIDs) > 0 {
		client, err := s.cfg.NewPlaud()
		if err == nil {
			err = client.TrashFiles(r.Context(), plaudIDs)
		}
		if err != nil {
			s.failPlaud(w, r, err, "Plaud couldn't delete this. Try again in a moment.")
			return
		}
	}
	// Forgotten until Plaud lists them again, so no job can start on them.
	if err := s.store.forgetRecordings(ids); err != nil {
		fail(w, err)
		return
	}
	if err := s.erase(gone); err != nil {
		fail(w, err)
		return
	}
	if err := s.clearAudioErrors(ids); err != nil { // these no longer belong in the list
		fail(w, err)
		return
	}
	s.forgetLibrary()
	s.tell("trashed", ids)
	// Last, because it can't be undone if Plaud refuses.
	noteErr := deleteNote(notePath)
	if noteErr != nil {
		log.Printf("delete note: %v", noteErr)
	}
	writeJSON(w, http.StatusOK, map[string]any{"recordingIds": ids, "noteKept": noteErr != nil})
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

// deleteNote permanently deletes a note from the vault. One that is already
// gone is fine.
func deleteNote(notePath string) error {
	if notePath == "" {
		return nil
	}
	cfg, err := config.Effective()
	if err != nil {
		return err
	}
	if err := checkVault(cfg.ObsidianVault); err != nil {
		return err
	}
	p := filepath.Join(cfg.ObsidianVault, notePath)
	if _, ok := insideVault(cfg.ObsidianVault, p); !ok {
		return nil
	}
	return os.Remove(p)
}
