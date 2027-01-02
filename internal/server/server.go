// Package server is the HTTP API behind the web app. It lists Plaud
// recordings, queues jobs that turn them into notes, and reports progress.
package server

import (
	"audio2note/internal/config"
	"audio2note/internal/plaud"
	"audio2note/internal/plaudflow"
	"audio2note/internal/summarizer"
	"audio2note/internal/transcriber"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Config is everything the server depends on; tests swap in fakes.
type Config struct {
	Token     string // bearer token every request must carry
	Password  string // what the user signs in with
	DataDir   string // job history and transcripts
	SkillsDir string // skills the user offers the summarizer; may be empty
	// ClaudeSkillsDir is where claude reads skills from. The server owns this
	// directory and rewrites it, so leave it empty outside a container.
	ClaudeSkillsDir string
	ClaudeToken     string // only used to track its age; empty if claude has its own login
	Transcriber     transcriber.Transcriber
	Summarizer      summarizer.Summarizer
	NewPlaud        func() (plaud.Client, error) // called per use, so a new token applies at once
	CheckToken      func(ctx context.Context, token string) error
	CheckRunner     func(context.Context) error
	CheckClaude     func() error
}

type Server struct {
	cfg   Config
	store *store

	mu            sync.Mutex // guards the fields below
	jobs          []Job      // oldest first
	runningID     string
	cancelRunning context.CancelFunc
	listeners     map[chan event]bool
	reserved      map[string]bool // recordings being trashed, restored or deleted
	library       []Recording     // whole library, for search
	libraryAt     time.Time

	configMu  sync.Mutex // serializes config file read-modify-write
	promptsMu sync.Mutex // likewise for saved prompts
	wakeup    chan struct{}

	sessionsMu  sync.Mutex
	sessions    map[string]time.Time // sessionID → expiry
	signInMu    sync.Mutex           // held while a password is checked
	signInDelay time.Duration        // how long a wrong password takes
}

// libraryTTL is how long search reuses the full recording list.
const libraryTTL = time.Minute

// New opens the store and starts the job worker, which stops when ctx ends.
func New(ctx context.Context, cfg Config) (*Server, error) {
	if len(cfg.Token) < 16 {
		return nil, errors.New("the API token must be at least 16 characters")
	}
	if len(cfg.Password) < minPassword {
		return nil, fmt.Errorf("the sign-in password must be at least %d characters", minPassword)
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "jobs"), 0o700); err != nil {
		return nil, err
	}
	st, err := openStore(filepath.Join(cfg.DataDir, "audio2note.db"))
	if err != nil {
		return nil, fmt.Errorf("open job history: %w", err)
	}
	s := &Server{cfg: cfg, store: st, listeners: map[chan event]bool{}, reserved: map[string]bool{}, wakeup: make(chan struct{}, 1), sessions: map[string]time.Time{}, signInDelay: time.Second}
	if s.jobs, err = st.jobs(); err != nil {
		return nil, fmt.Errorf("load job history: %w", err)
	}
	if err := st.setting(sessionsKey, &s.sessions); err != nil {
		return nil, fmt.Errorf("load sessions: %w", err)
	}
	if err := s.trackClaudeToken(); err != nil {
		return nil, fmt.Errorf("load claude token record: %w", err)
	}
	for _, j := range s.jobs {
		if j.State.running() {
			if _, err := s.update(j.ID, func(j *Job) error {
				j.Error = "The server restarted while this was in progress."
				setState(j, Failed)
				return nil
			}); err != nil {
				return nil, err
			}
		}
	}
	go s.work(ctx)
	return s, nil
}

// Handler returns the HTTP API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/session", s.getSession)
	mux.HandleFunc("POST /v1/session", s.postSession)
	mux.HandleFunc("DELETE /v1/session", s.deleteSession)
	mux.HandleFunc("GET /v1/status", s.getStatus)
	mux.HandleFunc("GET /v1/recordings", s.getRecordings)
	mux.HandleFunc("DELETE /v1/recordings", s.trashRecordings)
	mux.HandleFunc("GET /v1/trash", s.getTrash)
	mux.HandleFunc("POST /v1/trash/{id}/restore", s.postRestore)
	mux.HandleFunc("DELETE /v1/trash/{id}", s.deleteForever)
	mux.HandleFunc("GET /v1/jobs", s.getJobs)
	mux.HandleFunc("POST /v1/jobs", s.postJob)
	mux.HandleFunc("GET /v1/jobs/{id}", s.getJob)
	mux.HandleFunc("POST /v1/jobs/{id}/cancel", s.jobAction(s.cancelJob))
	mux.HandleFunc("POST /v1/jobs/{id}/retry", s.postRetry)
	mux.HandleFunc("DELETE /v1/jobs/{id}/audio", s.deleteAudioOf)
	mux.HandleFunc("GET /v1/jobs/{id}/speakers", s.getSpeakers)
	mux.HandleFunc("PUT /v1/jobs/{id}/speakers", s.putSpeakers)
	mux.HandleFunc("GET /v1/jobs/{id}/note", s.getNote)
	mux.HandleFunc("GET /v1/jobs/{id}/transcript", s.getTranscript)
	mux.HandleFunc("GET /v1/events", s.getEvents)
	mux.HandleFunc("GET /v1/prompts", s.getPrompts)
	mux.HandleFunc("POST /v1/prompts", s.putPrompt)
	mux.HandleFunc("PUT /v1/prompts/{id}", s.putPrompt)
	mux.HandleFunc("DELETE /v1/prompts/{id}", s.deletePrompt)
	mux.HandleFunc("GET /v1/skills", s.getSkills)
	mux.HandleFunc("PUT /v1/skills", s.putSkills)
	mux.HandleFunc("GET /v1/config", s.getConfig)
	mux.HandleFunc("PATCH /v1/config", s.patchConfig)

	want := []byte("Bearer " + s.cfg.Token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			fmt.Fprintln(w, "ok")
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "Missing or wrong API token.")
			return
		}
		// The token only proves the request came through the web app. Seeing or
		// changing anything also takes a signed-in session.
		if r.URL.Path != "/v1/session" && !s.signedIn(r) {
			writeError(w, http.StatusUnauthorized, "signed_out", "Sign in to continue.")
			return
		}
		// The web proxy adds the token to any request it forwards, so a page
		// on another site could otherwise change things through it. Browsers
		// can't send JSON cross-origin without a preflight we never grant.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
				writeError(w, http.StatusUnsupportedMediaType, "bad_request", "Send application/json.")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// fail maps an error to a response.
func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, os.ErrNotExist):
		writeError(w, http.StatusNotFound, "not_found", "Not found.")
	case errors.Is(err, errConflict):
		msg := strings.TrimPrefix(err.Error(), errConflict.Error()+": ")
		writeError(w, http.StatusConflict, "conflict", strings.ToUpper(msg[:1])+msg[1:]+".")
	default:
		log.Printf("request failed: %v", err)
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "Invalid request: "+err.Error())
		return false
	}
	return true
}

func (s *Server) getStatus(w http.ResponseWriter, r *http.Request) {
	msg := func(err error) string {
		if err != nil {
			return err.Error()
		}
		return ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	cfg, err := config.Effective()
	if err == nil {
		err = checkVault(cfg.ObsidianVault)
	}
	token := s.claudeToken()
	writeJSON(w, http.StatusOK, map[string]any{
		"claudeRejected": token.Rejected, "claudeExpiring": s.cfg.ClaudeToken != "" && token.expiring(), "claudeTokenAdded": token.AddedAt,
		"runner": msg(s.cfg.CheckRunner(ctx)), "claude": msg(s.cfg.CheckClaude()), "vault": msg(err),
	})
}

type recordingView struct {
	Recording
	Untitled bool `json:"untitled"`
	Job      *Job `json:"job"` // latest job that includes this recording
}

func (s *Server) getRecordings(w http.ResponseWriter, r *http.Request) {
	recs, next, err := s.listRecordings(r.Context(), r.URL.Query().Get("cursor"), strings.TrimSpace(r.URL.Query().Get("q")))
	if err != nil {
		s.failPlaud(w, r, err, "Couldn't get your recordings from Plaud.")
		return
	}
	deleteAudio, err := s.deleteAudio()
	if err != nil {
		fail(w, err)
		return
	}
	// deleteAudio comes along because it is the starting choice for each new job.
	writeJSON(w, http.StatusOK, map[string]any{"items": s.views(recs), "nextCursor": next, "deleteAudio": deleteAudio})
}

// views adds what the server knows about each recording.
func (s *Server) views(recs []Recording) []recordingView {
	latest := map[string]*Job{}
	s.mu.Lock()
	for _, j := range s.jobs {
		for _, rec := range j.Recordings {
			latest[rec.ID] = &j
		}
	}
	s.mu.Unlock()
	views := make([]recordingView, len(recs))
	for i, rec := range recs {
		views[i] = recordingView{Recording: rec, Untitled: plaudflow.IsDefaultName(rec.Name), Job: latest[rec.ID]}
	}
	return views
}

func toRecordings(files []plaud.File) []Recording {
	recs := make([]Recording, len(files))
	for i, f := range files {
		recs[i] = Recording{ID: string(f.ID), Name: f.Filename, DurationMS: f.Duration.Milliseconds(), RecordedAt: f.CreatedAt}
	}
	return recs
}

// listRecordings returns one page, or every match when query is set (Plaud has
// no search, so the whole library is loaded and filtered here). Recordings that
// are gone from Plaud but still have a job are included.
func (s *Server) listRecordings(ctx context.Context, cursor, query string) ([]Recording, string, error) {
	client, err := s.cfg.NewPlaud()
	if err != nil {
		return nil, "", err
	}
	page := func(cursor string) ([]Recording, string, error) {
		files, next, err := client.ListPageBasic(ctx, cursor)
		if err != nil {
			return nil, "", err
		}
		recs := toRecordings(files)
		return recs, next, s.store.saveRecordings(recs)
	}
	if query == "" {
		return s.pageWithKept(cursor, page)
	}
	s.mu.Lock()
	all, fresh := s.library, time.Since(s.libraryAt) < libraryTTL
	s.mu.Unlock()
	if !fresh {
		all = nil
		for next := ""; ; {
			var recs []Recording
			if recs, next, err = page(next); err != nil {
				return nil, "", err
			}
			all = append(all, recs...)
			if next == "" {
				break
			}
		}
		s.mu.Lock()
		s.library, s.libraryAt = all, time.Now()
		s.mu.Unlock()
	}
	matches := []Recording{}
	query = strings.ToLower(query)
	titles := s.noteTitles()
	for _, r := range s.withKept(all, time.Time{}, time.Time{}) {
		if strings.Contains(strings.ToLower(r.Name), query) || strings.Contains(strings.ToLower(titles[r.ID]), query) {
			matches = append(matches, r)
		}
	}
	return matches, "", nil
}

func (s *Server) forgetLibrary() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.library, s.libraryAt = nil, time.Time{}
}

// failPlaud tells a rejected token apart from other Plaud trouble. Plaud
// answers a bad token with a 4xx that isn't always 401, so any 4xx is
// confirmed against the token check before blaming the token. Other trouble is
// explained with message.
func (s *Server) failPlaud(w http.ResponseWriter, r *http.Request, err error, message string) {
	bad := errors.Is(err, plaud.ErrMissing)
	if !bad && rejected(err) {
		if client, cerr := s.cfg.NewPlaud(); cerr == nil {
			bad = rejected(client.Validate(r.Context()))
		}
	}
	if bad {
		writeError(w, http.StatusBadGateway, "plaud_auth", "Plaud didn't accept the saved token.")
		return
	}
	log.Printf("plaud: %v", err)
	writeError(w, http.StatusBadGateway, "plaud_unavailable", message)
}

func rejected(err error) bool {
	var he *plaud.HTTPError
	return errors.As(err, &he) && he.Status >= 400 && he.Status < 500 && he.Status != http.StatusTooManyRequests
}

func (s *Server) getJobs(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	jobs := slices.Clone(s.jobs)
	s.mu.Unlock()
	slices.Reverse(jobs)
	if jobs == nil {
		jobs = []Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs})
}

func (s *Server) postJob(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RecordingIDs []string `json:"recordingIds"`
		Options
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.RecordingIDs) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "Choose at least one recording.")
		return
	}
	recs := []Recording{}
	for _, id := range req.RecordingIDs {
		if s.audioGone(id) {
			fail(w, errAudioGone)
			return
		}
		rec, ok, err := s.store.recording(id)
		if err != nil {
			fail(w, err)
			return
		}
		if !ok || slices.ContainsFunc(recs, func(r Recording) bool { return r.ID == id }) {
			writeError(w, http.StatusBadRequest, "bad_request", "Unknown or repeated recording. Refresh the list and try again.")
			return
		}
		recs = append(recs, rec)
	}
	slices.SortStableFunc(recs, func(a, b Recording) int { return a.RecordedAt.Compare(b.RecordedAt) })
	j, err := s.createJob(recs, req.Options)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, j)
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	s.jobAction(s.job)(w, r)
}

func (s *Server) jobAction(fn func(string) (Job, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		j, err := fn(r.PathValue("id"))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, j)
	}
}

func (s *Server) postRetry(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExtraPrompt *string `json:"extraPrompt"` // omit to keep the job's instructions
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.jobAction(func(id string) (Job, error) { return s.retry(id, req.ExtraPrompt) })(w, r)
}

func (s *Server) getSpeakers(w http.ResponseWriter, r *http.Request) {
	j, err := s.job(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	speakers, err := s.speakers(j.ID)
	if err != nil {
		fail(w, err)
		return
	}
	type view struct {
		Name   string   `json:"name"`
		Quotes []string `json:"quotes"`
	}
	out := make([]view, len(speakers))
	for i, sp := range speakers {
		out[i] = view{Name: sp.Name, Quotes: make([]string, len(sp.Quotes))}
		for k, q := range sp.Quotes {
			out[i].Quotes[k] = q.Text
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) putSpeakers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Names map[string]string `json:"names"` // current label → new name; blank keeps the label
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.jobAction(func(id string) (Job, error) { return s.nameSpeakers(id, req.Names) })(w, r)
}

func (s *Server) getNote(w http.ResponseWriter, r *http.Request) {
	j, err := s.job(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	cfg, err := config.Effective()
	if err != nil {
		fail(w, err)
		return
	}
	p := filepath.Join(cfg.ObsidianVault, j.NotePath)
	if _, ok := insideVault(cfg.ObsidianVault, p); j.NotePath == "" || !ok {
		writeError(w, http.StatusNotFound, "not_found", "The note isn't in the vault anymore. It may have been moved or renamed.")
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"markdown": string(b)})
}

type segment struct {
	Speaker string  `json:"speaker"`
	Text    string  `json:"text"`
	Start   float64 `json:"start"` // milliseconds
}

func (s *Server) getTranscript(w http.ResponseWriter, r *http.Request) {
	j, err := s.job(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	segments, err := s.transcript(j.ID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": segments})
}

func (s *Server) transcript(id string) ([]segment, error) {
	b, err := os.ReadFile(s.transcriptPath(id))
	if err != nil {
		return nil, err
	}
	// MacWhisper writes {"segments": [...]}; after a speaker rename the file
	// is the bare array.
	var doc struct {
		Segments []segment `json:"segments"`
	}
	if json.Unmarshal(b, &doc) != nil {
		if err := json.Unmarshal(b, &doc.Segments); err != nil {
			return nil, fmt.Errorf("read transcript: %w", err)
		}
	}
	if doc.Segments == nil {
		doc.Segments = []segment{}
	}
	return doc.Segments, nil
}

// event is one message to the web app: a "job" that changed, or recordings
// that were "trashed" or "restored".
type event struct {
	name string
	data any
}

// publish sends e to every event stream. Callers hold s.mu. A listener that
// has fallen behind is dropped; its browser reconnects and reloads.
func (s *Server) publish(e event) {
	for ch := range s.listeners {
		select {
		case ch <- e:
		default:
			delete(s.listeners, ch)
			close(ch)
		}
	}
}

func (s *Server) getEvents(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	ch := make(chan event, 32)
	s.mu.Lock()
	s.listeners[ch] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.listeners, ch)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, ": connected\n\n")
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		if rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			fmt.Fprint(w, ": keep-alive\n\n")
		case e, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(e.data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.name, b)
		}
	}
}
