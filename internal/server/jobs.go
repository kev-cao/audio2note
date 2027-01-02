package server

import (
	"audio2note/internal/adapters/macwhisper"
	"audio2note/internal/config"
	"audio2note/internal/pipeline"
	"audio2note/internal/plaud"
	"audio2note/internal/plaudflow"
	"audio2note/internal/transcriber"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var (
	errNotFound = errors.New("not found")
	errConflict = errors.New("conflict")

	errAudioGone = fmt.Errorf("%w: the audio was deleted from Plaud, so this can't be transcribed", errConflict)
)

// summarizerArgs replaces the claudecode adapter's defaults. Transcripts are
// untrusted text, so the summarizer can read and write files in the job's
// folder and the vault and use skills, but gets no shell or web access.
func (s *Server) summarizerArgs(id, vault, model string) []string {
	args := []string{
		"--permission-mode", "acceptEdits",
		"--allowed-tools", "Skill",
		"--disallowed-tools", "Bash,WebFetch,WebSearch",
		"--add-dir", s.jobDir(id), "--add-dir", vault,
	}
	if s.cfg.ClaudeSkillsDir != "" {
		args = append(args, "--add-dir", s.cfg.ClaudeSkillsDir)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

func (s *Server) jobDir(id string) string { return filepath.Join(s.cfg.DataDir, "jobs", id) }

func (s *Server) transcriptPath(id string) string {
	return filepath.Join(s.jobDir(id), "transcript.json")
}

// update applies fn to a job under the lock, persists it and tells listeners.
// fn returning an error leaves the job unchanged.
func (s *Server) update(id string, fn func(*Job) error) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.jobs, func(j Job) bool { return j.ID == id })
	if i < 0 {
		return Job{}, errNotFound
	}
	j := s.jobs[i]
	j.Stages = slices.Clone(j.Stages)
	if err := fn(&j); err != nil {
		return Job{}, err
	}
	j.Rev++
	if err := s.store.saveJob(j); err != nil {
		return Job{}, err
	}
	s.jobs[i] = j
	s.publish(event{"job", j})
	return j, nil
}

// setState moves a job to state, closing the open stage and starting a new one
// for running states.
func setState(j *Job, state State) {
	now := time.Now()
	if n := len(j.Stages); n > 0 && j.Stages[n-1].FinishedAt == nil {
		j.Stages[n-1].FinishedAt = &now
	}
	if state.running() {
		j.Stages = append(j.Stages, Stage{Name: state, StartedAt: now})
	}
	j.State = state
	j.FinishedAt = nil
	if state.finished() {
		j.FinishedAt = &now
	}
}

func (s *Server) job(id string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.ID == id {
			return j, nil
		}
	}
	return Job{}, errNotFound
}

func (s *Server) createJob(recs []Recording, opts Options) (Job, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return Job{}, err
	}
	j := Job{ID: hex.EncodeToString(b), Recordings: recs, Options: opts, State: Queued, Stages: []Stage{}, CreatedAt: time.Now()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isReserved(recs) {
		return Job{}, fmt.Errorf("%w: one of these recordings is being deleted", errConflict)
	}
	for _, other := range s.jobs {
		// Checked again under the lock, in case it was deleted just now.
		if slices.ContainsFunc(recs, func(r Recording) bool { return other.audioGone(r.ID) }) {
			return Job{}, errAudioGone
		}
		if other.State.finished() {
			continue
		}
		for _, r := range recs {
			if slices.ContainsFunc(other.Recordings, func(o Recording) bool { return o.ID == r.ID }) {
				return Job{}, fmt.Errorf("%w: one of these recordings is already being processed", errConflict)
			}
		}
	}
	if err := s.store.saveJob(j); err != nil {
		return Job{}, err
	}
	s.jobs = append(s.jobs, j)
	s.publish(event{"job", j})
	s.wake()
	return j, nil
}

// retry queues a finished job again, reusing its transcript when there is one.
// A non-nil extraPrompt replaces the job's extra instructions.
func (s *Server) retry(id string, extraPrompt *string) (Job, error) {
	j, err := s.update(id, func(j *Job) error {
		if !j.State.finished() {
			return fmt.Errorf("%w: this job is still in progress", errConflict)
		}
		if s.isReserved(j.Recordings) {
			return fmt.Errorf("%w: this is being deleted", errConflict)
		}
		if !j.HasTranscript && slices.ContainsFunc(j.Recordings, func(r Recording) bool { return j.audioGone(r.ID) }) {
			return errAudioGone
		}
		if extraPrompt != nil {
			j.Options.ExtraPrompt = *extraPrompt
		}
		j.Error, j.Stages = "", []Stage{}
		setState(j, Queued)
		return nil
	})
	s.wake()
	return j, err
}

func (s *Server) cancelJob(id string) (Job, error) {
	j, err := s.update(id, func(j *Job) error {
		if j.State.finished() {
			return fmt.Errorf("%w: this job has already finished", errConflict)
		}
		setState(j, Cancelled)
		return nil
	})
	if err != nil {
		return j, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runningID == id {
		s.cancelRunning()
	}
	return j, nil
}

func (s *Server) nameSpeakers(id string, names map[string]string) (Job, error) {
	renames := map[string]string{}
	for from, to := range names {
		if to = strings.TrimSpace(to); to != "" && to != from {
			renames[from] = to
		}
	}
	j, err := s.update(id, func(j *Job) error {
		if j.State != AwaitingSpeakers {
			return fmt.Errorf("%w: this job isn't waiting for speaker names", errConflict)
		}
		if err := (macwhisper.MacWhisper{}).ApplyRenames(s.transcriptPath(id), renames); err != nil {
			return err
		}
		j.SpeakersReviewed = true
		setState(j, Queued)
		return nil
	})
	s.wake()
	return j, err
}

func (s *Server) wake() {
	select {
	case s.wakeup <- struct{}{}:
	default:
	}
}

// work runs queued jobs one at a time, oldest first, until ctx ends.
func (s *Server) work(ctx context.Context) {
	for {
		s.mu.Lock()
		i := slices.IndexFunc(s.jobs, func(j Job) bool { return j.State == Queued })
		var id string
		var jobCtx context.Context
		if i >= 0 {
			id = s.jobs[i].ID
			jobCtx, s.cancelRunning = context.WithCancel(ctx)
			s.runningID = id
		}
		s.mu.Unlock()
		if i < 0 {
			select {
			case <-ctx.Done():
				return
			case <-s.wakeup:
				continue
			}
		}
		err := s.runJob(jobCtx, id)
		s.mu.Lock()
		s.cancelRunning()
		s.runningID = ""
		s.mu.Unlock()
		if ctx.Err() != nil {
			return // recover() marks the job interrupted on next start
		}
		if err != nil {
			_, uerr := s.update(id, func(j *Job) error {
				if j.State.finished() {
					return nil // cancelled meanwhile
				}
				j.Error = err.Error()
				setState(j, Failed)
				return nil
			})
			log.Printf("job %s: %v", id, errors.Join(err, uerr))
		}
	}
}

// enter moves the running job to state unless it was cancelled.
func (s *Server) enter(id string, state State) (Job, error) {
	return s.update(id, func(j *Job) error {
		if j.State.finished() {
			return context.Canceled
		}
		setState(j, state)
		return nil
	})
}

func (s *Server) runJob(ctx context.Context, id string) error {
	j, err := s.job(id)
	if err != nil {
		return err
	}
	cfg, err := config.Effective()
	if err != nil {
		return err
	}
	if err := checkVault(cfg.ObsidianVault); err != nil {
		return err
	}
	client, err := s.cfg.NewPlaud()
	if err != nil {
		return err
	}
	files := make([]plaud.File, len(j.Recordings))
	for i, r := range j.Recordings {
		files[i] = plaud.File{ID: plaud.ID(r.ID), Filename: r.Name, Duration: time.Duration(r.DurationMS) * time.Millisecond, CreatedAt: r.RecordedAt}
	}
	if !j.HasTranscript {
		if err := s.transcribe(ctx, id, client, files, j.Options.ReviewSpeakers); err != nil {
			return err
		}
	}
	// Also on a retry, in case the last attempt didn't get this far.
	if j.Options.DeleteAudio {
		if err := s.deleteTranscribedAudio(ctx, id, client); err != nil {
			return err
		}
	}
	if j.Options.ReviewSpeakers && !j.SpeakersReviewed {
		ok, err := (macwhisper.MacWhisper{}).EnsureSpeakerLabels(s.transcriptPath(id))
		if err != nil {
			return err
		}
		if ok {
			_, err := s.enter(id, AwaitingSpeakers)
			return err
		}
	}
	return s.summarize(ctx, id, cfg, client, files)
}

func (s *Server) transcribe(ctx context.Context, id string, client plaud.Client, files []plaud.File, speakers bool) error {
	if _, err := s.enter(id, Downloading); err != nil {
		return err
	}
	dir := s.jobDir(id)
	audioDir := filepath.Join(dir, "audio")
	if err := os.MkdirAll(audioDir, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(audioDir)
	files, err := client.WithDetails(ctx, files)
	if err != nil {
		return err
	}
	audio, err := plaudflow.Download(ctx, client, files, audioDir, log.Printf)
	if err != nil {
		return err
	}
	highlights, err := plaudflow.Highlights(ctx, client, files, log.Printf)
	if err != nil {
		return err
	}
	if _, err := s.enter(id, Transcribing); err != nil {
		return err
	}
	var args []string
	if speakers {
		args = []string{"--speakers"}
	}
	// Written under a temporary name so an interrupted run never leaves a
	// partial transcript that looks complete.
	tmp := filepath.Join(dir, "transcript.partial.json")
	if _, err := pipeline.Run(ctx, pipeline.Options{
		AudioFile: audio, TranscriptFile: tmp, Transcriber: s.cfg.Transcriber,
		TranscriberArgs: args, SkipSummarize: true,
	}); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.transcriptPath(id)); err != nil {
		return err
	}
	_, err = s.update(id, func(j *Job) error {
		j.HasTranscript, j.SpeakersReviewed, j.Highlights = true, false, highlights
		return nil
	})
	return err
}

func (s *Server) summarize(ctx context.Context, id string, cfg config.Config, client plaud.Client, files []plaud.File) error {
	j, err := s.enter(id, Summarizing)
	if err != nil {
		return err
	}
	if err := s.installSkills(); err != nil {
		return fmt.Errorf("prepare skills: %w", err)
	}
	model, err := s.claudeModel()
	if err != nil {
		return err
	}
	start := time.Now()
	res, err := pipeline.Run(ctx, pipeline.Options{
		SkipTranscribe: true, TranscriptFile: s.transcriptPath(id),
		Transcriber: s.cfg.Transcriber, Summarizer: s.cfg.Summarizer,
		SummarizerArgs: s.summarizerArgs(id, cfg.ObsidianVault, model), SummarizerNoDefaults: true,
		ObsidianVault: cfg.ObsidianVault, BasePrompt: cfg.BasePrompt, ExtraPrompt: j.Options.ExtraPrompt,
		Highlights: j.Highlights, RequestTitle: true, RequestNotePath: true,
	})
	s.noteClaudeLogin(err)
	if err != nil {
		return err
	}
	note := locateNote(cfg.ObsidianVault, res.NotePath, start)
	if note == "" {
		return errors.New("the summarizer finished but didn't save a note in the vault")
	}
	if _, err := s.update(id, func(j *Job) error {
		if j.State.finished() {
			return context.Canceled
		}
		j.Title, j.NotePath, j.VaultName = res.Title, note, filepath.Base(cfg.ObsidianVault)
		setState(j, Done)
		return nil
	}); err != nil {
		return err
	}
	files = slices.DeleteFunc(files, func(f plaud.File) bool { return j.audioGone(string(f.ID)) })
	if j.Options.RenameInPlaud && len(files) > 0 {
		plaudflow.Rename(ctx, client, files, res.Title, log.Printf)
		s.forgetLibrary()
	}
	return nil
}

func checkVault(vault string) error {
	if vault == "" {
		return errors.New("no Obsidian vault is set")
	}
	if fi, err := os.Stat(vault); err != nil || !fi.IsDir() {
		return fmt.Errorf("the Obsidian vault %s isn't available to the server; if you moved it, update VAULT_PATH in deploy/api/.env too", vault)
	}
	return nil
}

// locateNote returns the note's path relative to vault. It uses the path the
// model reported when that is a Markdown file inside the vault written since
// start, and otherwise the newest Markdown file written since start.
func locateNote(vault, reported string, start time.Time) string {
	since := start.Add(-2 * time.Second) // allow for coarse file timestamps
	if reported != "" {
		if !filepath.IsAbs(reported) {
			reported = filepath.Join(vault, reported)
		}
		if rel, ok := insideVault(vault, reported); ok {
			if fi, err := os.Stat(reported); err == nil && fi.ModTime().After(since) {
				return rel
			}
		}
	}
	var newest string
	var newestTime time.Time
	_ = filepath.WalkDir(vault, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != vault && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if fi, err := d.Info(); err == nil && filepath.Ext(p) == ".md" && fi.Mode().IsRegular() &&
			fi.ModTime().After(since) && fi.ModTime().After(newestTime) {
			newest, newestTime = p, fi.ModTime()
		}
		return nil
	})
	if newest == "" {
		return ""
	}
	rel, _ := insideVault(vault, newest)
	return rel
}

// insideVault resolves symlinks and reports p's vault-relative path if p is a
// Markdown file that really lives in the vault.
func insideVault(vault, p string) (string, bool) {
	root, err := filepath.EvalSymlinks(vault)
	if err != nil {
		return "", false
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || !filepath.IsLocal(rel) || filepath.Ext(rel) != ".md" {
		return "", false
	}
	return rel, true
}

// speakers lists who appears in a job's transcript.
func (s *Server) speakers(id string) ([]transcriber.Speaker, error) {
	return (macwhisper.MacWhisper{}).LoadSpeakers(s.transcriptPath(id))
}
