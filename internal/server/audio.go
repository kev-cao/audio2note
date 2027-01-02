package server

import (
	"audio2note/internal/plaud"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Deleting a recording's audio removes it from Plaud for good but keeps its
// jobs. Plaud then stops listing it, so the server adds it back to the list.

// audioGone reports whether the recording no longer exists in Plaud.
func (j Job) audioGone(id string) bool {
	return slices.Contains(j.AudioDeleted, id) || slices.Contains(j.Erased, id)
}

func (s *Server) audioGone(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.jobs, func(j Job) bool { return j.audioGone(id) })
}

// deleteAudioOf answers a request to delete the audio behind a finished job.
func (s *Server) deleteAudioOf(w http.ResponseWriter, r *http.Request) {
	j, err := s.job(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if !j.HasTranscript {
		fail(w, fmt.Errorf("%w: this has no transcript yet, and the audio is the only copy", errConflict))
		return
	}
	ids := make([]string, len(j.Recordings))
	for i, rec := range j.Recordings {
		ids[i] = rec.ID
	}
	if err := s.reserve(ids); err != nil {
		fail(w, err)
		return
	}
	defer s.release(ids)
	client, err := s.cfg.NewPlaud()
	if err == nil {
		err = s.deleteAudioFiles(r.Context(), j, client)
	}
	if err != nil {
		s.failPlaud(w, r, err, "Plaud couldn't delete the audio. Try again in a moment.")
		return
	}
	s.jobAction(s.job)(w, r)
}

// deleteTranscribedAudio deletes the running job's audio after transcription.
// A failure is recorded on the job but doesn't stop the summary.
func (s *Server) deleteTranscribedAudio(ctx context.Context, id string, client plaud.Client) error {
	j, err := s.job(id)
	if err != nil {
		return err
	}
	if j.State.finished() {
		return context.Canceled
	}
	speech, err := s.hasSpeech(id)
	if err != nil {
		return err
	}
	if !speech {
		// More likely a failed transcription than a silent recording.
		_, err := s.update(id, func(j *Job) error {
			j.AudioError = "No speech was found, so the audio was kept in Plaud."
			return nil
		})
		return err
	}
	if err := s.deleteAudioFiles(ctx, j, client); err != nil {
		log.Printf("job %s: delete audio: %v", id, err)
	}
	return nil
}

// deleteAudioFiles permanently deletes a job's recordings from Plaud and marks
// every job made from them. Callers make sure nothing else is using them.
func (s *Server) deleteAudioFiles(ctx context.Context, j Job, client plaud.Client) error {
	var ids []plaud.ID
	for _, r := range j.Recordings {
		if !j.audioGone(r.ID) {
			ids = append(ids, plaud.ID(r.ID))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// Closing the page or cancelling the job mustn't leave this half done.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	// Set before trying, and cleared by success. If this fails or the server
	// stops partway, the recording may be in Plaud's trash, and this keeps it
	// in the list so it can be tried again.
	if _, err := s.update(j.ID, func(j *Job) error {
		j.AudioError = "The audio couldn't be deleted from Plaud, so it may still be there."
		return nil
	}); err != nil {
		return err
	}
	gone, err := client.DeleteFiles(ctx, ids)
	return errors.Join(err, s.markAudioDeleted(gone))
}

func (s *Server) markAudioDeleted(gone []plaud.ID) error {
	if len(gone) == 0 {
		return nil
	}
	ids := make([]string, len(gone))
	names := map[string]string{}
	for i, id := range gone {
		ids[i] = string(id)
		// Keep the latest name, which may be newer than the job's.
		if rec, ok, err := s.store.recording(ids[i]); err == nil && ok {
			names[rec.ID] = rec.Name
		}
	}
	covering := func(j Job) bool { return j.covers(ids) }
	err := s.updateAll(covering, func(j *Job) {
		j.Recordings, j.AudioDeleted = slices.Clone(j.Recordings), slices.Clone(j.AudioDeleted)
		left := false
		for i, r := range j.Recordings {
			if name := names[r.ID]; name != "" {
				j.Recordings[i].Name = name
			}
			if slices.Contains(ids, r.ID) && !slices.Contains(j.AudioDeleted, r.ID) {
				j.AudioDeleted = append(j.AudioDeleted, r.ID)
			}
			left = left || !j.audioGone(r.ID)
		}
		if !left {
			j.AudioError = ""
		}
	})
	if err != nil {
		return err
	}
	s.forgetLibrary()
	return s.store.forgetRecordings(ids)
}

func (s *Server) clearAudioErrors(ids []string) error {
	return s.updateAll(func(j Job) bool { return j.AudioError != "" && j.covers(ids) }, func(j *Job) { j.AudioError = "" })
}

// updateAll applies fn to every job that matches.
func (s *Server) updateAll(match func(Job) bool, fn func(*Job)) error {
	s.mu.Lock()
	var jobs []string
	for _, j := range s.jobs {
		if match(j) {
			jobs = append(jobs, j.ID)
		}
	}
	s.mu.Unlock()
	for _, id := range jobs {
		if _, err := s.update(id, func(j *Job) error { fn(j); return nil }); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) hasSpeech(id string) (bool, error) {
	segments, err := s.transcript(id)
	return slices.ContainsFunc(segments, func(g segment) bool { return strings.TrimSpace(g.Text) != "" }), err
}

// noteTitles maps recordings to the title of their latest note.
func (s *Server) noteTitles() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	titles := map[string]string{}
	for _, j := range s.jobs {
		for _, r := range j.Recordings {
			titles[r.ID] = j.Title
		}
	}
	return titles
}

// withKept adds recordings Plaud no longer lists, or may not, to recs: those
// whose audio was deleted, and those where that failed partway. Only ones made
// at or after from and before until are added; a zero time is no limit. The
// result is newest first.
func (s *Server) withKept(recs []Recording, from, until time.Time) []Recording {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := map[string]Recording{}
	erased := map[string]bool{}
	for _, j := range s.jobs {
		for _, r := range j.Recordings {
			if slices.Contains(j.Erased, r.ID) {
				erased[r.ID] = true
			} else if j.audioGone(r.ID) || j.AudioError != "" {
				kept[r.ID] = r
			}
		}
	}
	out := slices.Clone(recs)
	for _, r := range recs {
		delete(kept, r.ID)
	}
	for id, r := range kept {
		if !erased[id] && !r.RecordedAt.Before(from) && (until.IsZero() || r.RecordedAt.Before(until)) {
			out = append(out, r)
		}
	}
	if len(out) > len(recs) {
		slices.SortStableFunc(out, func(a, b Recording) int { return b.RecordedAt.Compare(a.RecordedAt) })
	}
	return out
}

// pageWithKept gets one page from Plaud and adds the kept recordings from the
// same stretch of time. The cursor is Plaud's, prefixed with the time in
// milliseconds where the page before ended.
func (s *Server) pageWithKept(cursor string, page func(string) ([]Recording, string, error)) ([]Recording, string, error) {
	var until time.Time
	if at, rest, ok := strings.Cut(cursor, "|"); ok {
		if ms, err := strconv.ParseInt(at, 10, 64); err == nil {
			until, cursor = time.UnixMilli(ms), rest
		}
	}
	recs, next, err := page(cursor)
	if err != nil {
		return nil, "", err
	}
	if next == "" {
		return s.withKept(recs, time.Time{}, until), "", nil
	}
	from := until
	if n := len(recs); n > 0 && !recs[n-1].RecordedAt.IsZero() && (until.IsZero() || recs[n-1].RecordedAt.Before(until)) {
		from = recs[n-1].RecordedAt
	}
	if from.IsZero() { // no way to tell what this page spans, so leave it to the next
		return recs, next, nil
	}
	return s.withKept(recs, from, until), fmt.Sprintf("%d|%s", from.UnixMilli(), next), nil
}
