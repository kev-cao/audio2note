package server

import (
	"audio2note/internal/config"
	"audio2note/internal/plaud"
	"audio2note/internal/summarizer"
	"audio2note/internal/transcriber"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testToken    = "test-token-0123456789"
	testPassword = "correct horse"
)

type fakePlaud struct {
	plaud.Client
	mu       sync.Mutex
	listErr  error
	badAuth  bool
	renamed  map[plaud.ID]string
	trash    []plaud.TrashItem
	trashErr error
	onTrash  func()
}

func (f *fakePlaud) Validate(context.Context) error {
	if f.badAuth {
		return &plaud.HTTPError{Status: 400}
	}
	return nil
}
func (f *fakePlaud) ListPageBasic(_ context.Context, cursor string) ([]plaud.File, string, error) {
	if f.listErr != nil {
		return nil, "", f.listErr
	}
	if cursor == "p2" {
		return []plaud.File{{ID: "c", Filename: "Old planning", Duration: time.Minute, CreatedAt: time.UnixMilli(1000)}}, "", nil
	}
	return []plaud.File{
		{ID: "b", Filename: "2026-12-31 10:30:00", Duration: time.Minute, CreatedAt: time.UnixMilli(3000)},
		{ID: "a", Filename: "2026-12-31 10:00:00", Duration: time.Minute, CreatedAt: time.UnixMilli(2000)},
	}, "p2", nil
}
func (f *fakePlaud) WithDetails(_ context.Context, files []plaud.File) ([]plaud.File, error) {
	for i := range files {
		files[i].Extension = ".mp3"
	}
	return files, nil
}
func (f *fakePlaud) DownloadRecording(_ context.Context, _ plaud.ID, dest string) (string, error) {
	return dest, os.WriteFile(dest, []byte("AUDIO"), 0o600)
}
func (f *fakePlaud) GetHighlights(context.Context, plaud.ID) ([]plaud.Highlight, error) {
	return []plaud.Highlight{plaud.Highlight(5 * time.Second)}, nil
}
func (f *fakePlaud) RenameFile(_ context.Context, id plaud.ID, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renamed[id] = name
	return nil
}

func (f *fakePlaud) TrashFiles(_ context.Context, ids []plaud.ID) error {
	if f.onTrash != nil {
		f.onTrash()
	}
	if f.trashErr != nil {
		return f.trashErr
	}
	for _, id := range ids {
		f.trash = append(f.trash, plaud.TrashItem{NodeID: "n-" + string(id), Files: []plaud.File{{ID: id, Filename: "2026-12-31 10:00:00"}}})
	}
	return nil
}
func (f *fakePlaud) ListTrash(context.Context) ([]plaud.TrashItem, error) {
	return slices.Clone(f.trash), f.listErr
}
func (f *fakePlaud) RestoreTrash(_ context.Context, item plaud.TrashItem) error {
	if f.trashErr == nil {
		f.trash = slices.DeleteFunc(f.trash, func(t plaud.TrashItem) bool { return t.NodeID == item.NodeID })
	}
	return f.trashErr
}
func (f *fakePlaud) DeleteTrash(ctx context.Context, item plaud.TrashItem) error {
	return f.RestoreTrash(ctx, item)
}

type fakeTranscriber struct {
	mu    sync.Mutex
	calls int
	args  []string
	block bool
	out   string // transcript to write instead of the usual two speakers
}

func (*fakeTranscriber) Name() string { return "fake" }
func (f *fakeTranscriber) Transcribe(ctx context.Context, in transcriber.Input) error {
	f.mu.Lock()
	f.calls++
	f.args = in.ExtraArgs
	block, out := f.block, f.out
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	if out != "" {
		return os.WriteFile(in.OutputFile, []byte(out), 0o600)
	}
	return os.WriteFile(in.OutputFile, []byte(`{"segments":[{"speaker":"Speaker 1","text":"Hello","start":1},{"speaker":"Speaker 2","text":"Hi","start":900}],"text":"Hello Hi"}`), 0o600)
}

type fakeSummarizer struct {
	mu         sync.Mutex
	err        error
	reported   string // NotePath to claim
	in         summarizer.Input
	transcript string
}

func (*fakeSummarizer) Name() string { return "fake" }
func (f *fakeSummarizer) Summarize(_ context.Context, in summarizer.Input) (summarizer.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := os.ReadFile(in.TranscriptFile)
	f.in, f.transcript = in, string(b)
	if f.err != nil {
		return summarizer.Result{}, f.err
	}
	err := os.WriteFile(filepath.Join(in.ObsidianVault, "Planning.md"), []byte("# Planning"), 0o600)
	return summarizer.Result{Title: "Planning", NotePath: f.reported}, err
}

type env struct {
	t     *testing.T
	srv   *Server
	h     http.Handler
	plaud *fakePlaud
	tr    *fakeTranscriber
	sum   *fakeSummarizer
	cfg   Config
	vault string
	// session is signed in once and must keep working across restarts.
	session *http.Cookie
}

func setup(t *testing.T) *env {
	home := t.TempDir()
	t.Setenv("HOME", home)
	vault := filepath.Join(home, "vault")
	if err := os.Mkdir(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(config.Config{ObsidianVault: vault, PlaudToken: "SECRET-TOKEN"}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, vault: vault, plaud: &fakePlaud{renamed: map[plaud.ID]string{}}, tr: &fakeTranscriber{}, sum: &fakeSummarizer{}}
	e.cfg = Config{
		Token: testToken, Password: testPassword, DataDir: filepath.Join(home, "data"), SkillsDir: filepath.Join(home, "skills"),
		ClaudeSkillsDir: filepath.Join(home, "claude-skills"),
		Transcriber:     e.tr, Summarizer: e.sum,
		NewPlaud: func() (plaud.Client, error) { return e.plaud, nil },
		CheckToken: func(_ context.Context, tok string) error {
			if tok != "good" {
				return &plaud.HTTPError{Status: 400}
			}
			return nil
		},
		CheckRunner: func(context.Context) error { return nil },
		CheckClaude: func() error { return nil },
	}
	e.start()
	return e
}

func (e *env) start() {
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	srv, err := New(ctx, e.cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { srv.store.db.Close() })
	srv.signInDelay = 0
	e.srv, e.h = srv, srv.Handler()
	if e.session == nil {
		e.session = e.signIn(testPassword, 200)
	}
}

func (e *env) do(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

// signIn returns the session cookie, or nil if none was set.
func (e *env) signIn(password string, wantStatus int) *http.Cookie {
	e.t.Helper()
	w := e.do("POST", "/v1/session", `{"password":"`+password+`"}`, nil)
	if w.Code != wantStatus {
		e.t.Fatalf("sign in: %d, want %d: %s", w.Code, wantStatus, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		return c
	}
	return nil
}

// call makes a signed-in request and decodes the JSON answer into out.
func (e *env) call(method, path, body string, wantStatus int, out any) string {
	e.t.Helper()
	w := e.do(method, path, body, e.session)
	if w.Code != wantStatus {
		e.t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, wantStatus, w.Body)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			e.t.Fatal(err)
		}
	}
	return w.Body.String()
}

func (e *env) create(body string) Job {
	e.t.Helper()
	e.call("GET", "/v1/recordings", "", 200, nil)
	var j Job
	e.call("POST", "/v1/jobs", body, 202, &j)
	return j
}

func (e *env) wait(id string, want State) Job {
	e.t.Helper()
	var j Job
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		e.call("GET", "/v1/jobs/"+id, "", 200, &j)
		if j.State == want {
			return j
		}
	}
	e.t.Fatalf("job is %s (%s), want %s", j.State, j.Error, want)
	return j
}

func TestJobRunsToNote(t *testing.T) {
	e := setup(t)
	j := e.wait(e.create(`{"recordingIds":["a"],"renameInPlaud":true,"extraPrompt":"be brief"}`).ID, Done)
	if j.Title != "Planning" || j.NotePath != "Planning.md" || j.VaultName != "vault" {
		t.Errorf("job = %+v", j)
	}
	var names []State
	for _, s := range j.Stages {
		names = append(names, s.Name)
		if s.FinishedAt == nil {
			t.Errorf("stage %s never finished", s.Name)
		}
	}
	if !slices.Equal(names, []State{Downloading, Transcribing, Summarizing}) {
		t.Errorf("stages = %v", names)
	}
	e.sum.mu.Lock()
	if e.sum.in.ExtraPrompt != "be brief" || len(e.sum.in.Highlights) != 1 || !e.sum.in.NoDefaults ||
		!slices.Contains(e.sum.in.ExtraArgs, "Bash,WebFetch,WebSearch") {
		t.Errorf("summarizer input = %+v", e.sum.in)
	}
	e.sum.mu.Unlock()
	if got := e.call("GET", "/v1/jobs/"+j.ID+"/note", "", 200, nil); !strings.Contains(got, "# Planning") {
		t.Errorf("note = %s", got)
	}
	if got := e.call("GET", "/v1/jobs/"+j.ID+"/transcript", "", 200, nil); !strings.Contains(got, `"start":900`) {
		t.Errorf("transcript = %s", got)
	}
	if _, err := os.Stat(filepath.Join(e.srv.jobDir(j.ID), "audio")); !os.IsNotExist(err) {
		t.Error("audio wasn't cleaned up")
	}
	for i := 0; ; i++ { // rename happens just after the job is marked done
		e.plaud.mu.Lock()
		got := e.plaud.renamed["a"]
		e.plaud.mu.Unlock()
		if got == "Planning" {
			break
		}
		if i > 1000 {
			t.Fatalf("Plaud name = %q", got)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSpeakerReviewPausesThenApplies(t *testing.T) {
	e := setup(t)
	id := e.create(`{"recordingIds":["a"],"reviewSpeakers":true}`).ID
	e.wait(id, AwaitingSpeakers)
	if !slices.Equal(e.tr.args, []string{"--speakers"}) {
		t.Errorf("transcriber args = %v", e.tr.args)
	}
	// A paused job must not hold up others.
	other := e.create(`{"recordingIds":["b"]}`)
	e.wait(other.ID, Done)
	var sp struct{ Items []struct{ Name string } }
	e.call("GET", "/v1/jobs/"+id+"/speakers", "", 200, &sp)
	if len(sp.Items) != 2 {
		t.Fatalf("speakers = %+v", sp)
	}
	e.call("PUT", "/v1/jobs/"+id+"/speakers", `{"names":{"Speaker 1":" Priya ","Speaker 2":""}}`, 200, nil)
	e.wait(id, Done)
	if !strings.Contains(e.sum.transcript, "Priya") || !strings.Contains(e.sum.transcript, "Speaker 2") {
		t.Errorf("transcript = %s", e.sum.transcript)
	}
	if got := e.call("GET", "/v1/jobs/"+id+"/transcript", "", 200, nil); !strings.Contains(got, "Priya") {
		t.Errorf("transcript after rename = %s", got)
	}
	e.call("PUT", "/v1/jobs/"+id+"/speakers", `{"names":{}}`, 409, nil)
}

func TestSpeakerReviewWithOneVoice(t *testing.T) {
	e := setup(t)
	// MacWhisper leaves labels out when it hears one voice.
	e.tr.out = `{"segments":[{"text":"Hello","start":1},{"text":"Bye","start":900}]}`
	id := e.create(`{"recordingIds":["a"],"reviewSpeakers":true}`).ID
	e.wait(id, AwaitingSpeakers)
	var sp struct {
		Items []struct {
			Name   string
			Quotes []string
		}
	}
	e.call("GET", "/v1/jobs/"+id+"/speakers", "", 200, &sp)
	if len(sp.Items) != 1 || sp.Items[0].Name != "Speaker 1" || len(sp.Items[0].Quotes) != 2 {
		t.Fatalf("speakers = %+v", sp)
	}
	e.call("PUT", "/v1/jobs/"+id+"/speakers", `{"names":{"Speaker 1":"Kevin"}}`, 200, nil)
	e.wait(id, Done)
	if strings.Count(e.sum.transcript, "Kevin") != 2 || !strings.Contains(e.sum.transcript, "900") {
		t.Errorf("transcript = %s", e.sum.transcript)
	}

	e.tr.mu.Lock()
	e.tr.out = `{"segments":[]}` // nobody spoke, so there is nobody to name
	e.tr.mu.Unlock()
	e.wait(e.create(`{"recordingIds":["b"],"reviewSpeakers":true}`).ID, Done)
}

func TestRetryReusesTranscript(t *testing.T) {
	e := setup(t)
	e.sum.err = errors.New("claude: signed out")
	j := e.wait(e.create(`{"recordingIds":["a"]}`).ID, Failed)
	if !strings.Contains(j.Error, "signed out") || !j.HasTranscript {
		t.Errorf("job = %+v", j)
	}
	e.sum.mu.Lock()
	e.sum.err = nil
	e.sum.mu.Unlock()
	e.call("POST", "/v1/jobs/"+j.ID+"/retry", "{}", 200, nil)
	e.wait(j.ID, Done)
	e.call("POST", "/v1/jobs/"+j.ID+"/retry", `{"extraPrompt":"shorter"}`, 200, nil)
	if j = e.wait(j.ID, Done); j.Options.ExtraPrompt != "shorter" || e.sum.in.ExtraPrompt != "shorter" {
		t.Errorf("extra prompt = %q, summarizer got %q", j.Options.ExtraPrompt, e.sum.in.ExtraPrompt)
	}
	if e.tr.calls != 1 {
		t.Errorf("transcribed %d times, want 1", e.tr.calls)
	}
}

func TestCancelAndConflict(t *testing.T) {
	e := setup(t)
	e.tr.block = true
	id := e.create(`{"recordingIds":["a"]}`).ID
	e.wait(id, Transcribing)
	e.call("POST", "/v1/jobs", `{"recordingIds":["a","b"]}`, 409, nil)
	e.call("POST", "/v1/jobs/"+id+"/cancel", "{}", 200, nil)
	e.tr.mu.Lock()
	e.tr.block = false
	e.tr.mu.Unlock()
	e.wait(e.create(`{"recordingIds":["b"]}`).ID, Done) // worker moved on
	e.wait(id, Cancelled)
}

func TestRestartFailsInterruptedJob(t *testing.T) {
	e := setup(t)
	e.tr.block = true
	id := e.create(`{"recordingIds":["a"]}`).ID
	e.wait(id, Transcribing)
	e.start() // second server over the same data, as after a crash
	if j := e.wait(id, Failed); !strings.Contains(j.Error, "restarted") {
		t.Errorf("error = %q", j.Error)
	}
}

func TestRecordingsListAndSearch(t *testing.T) {
	e := setup(t)
	var got struct {
		Items []struct {
			ID       string
			Untitled bool
			Job      *Job
		}
		NextCursor string
	}
	j := e.create(`{"recordingIds":["b","a"]}`)
	if j.Recordings[0].ID != "a" {
		t.Error("recordings should be joined oldest first")
	}
	e.call("GET", "/v1/recordings", "", 200, &got)
	if len(got.Items) != 2 || got.NextCursor != "p2" || !got.Items[0].Untitled || got.Items[0].Job == nil {
		t.Errorf("page = %+v", got)
	}
	e.call("GET", "/v1/recordings?q=PLAN", "", 200, &got)
	if len(got.Items) != 1 || got.Items[0].ID != "c" || got.Items[0].Untitled {
		t.Errorf("search = %+v", got)
	}
}

func TestPlaudErrors(t *testing.T) {
	e := setup(t)
	e.plaud.listErr = &plaud.HTTPError{Status: 400}
	if got := e.call("GET", "/v1/recordings", "", 502, nil); !strings.Contains(got, "plaud_unavailable") {
		t.Errorf("valid token, bad request: %s", got)
	}
	e.plaud.badAuth = true
	if got := e.call("GET", "/v1/recordings", "", 502, nil); !strings.Contains(got, "plaud_auth") {
		t.Errorf("bad token: %s", got)
	}
}

func TestConfigNeverRevealsToken(t *testing.T) {
	e := setup(t)
	bodies := []string{e.call("GET", "/v1/config", "", 200, nil)}
	if !strings.Contains(bodies[0], `"plaudTokenSet":true`) {
		t.Errorf("config = %s", bodies[0])
	}
	bodies = append(bodies, e.call("PATCH", "/v1/config", `{"plaudToken":"rejected-one"}`, 400, nil))
	if cfg, _ := config.Load(); cfg.PlaudToken != "SECRET-TOKEN" {
		t.Error("a rejected token replaced the saved one")
	}
	bodies = append(bodies, e.call("PATCH", "/v1/config", `{"plaudToken":" good ","basePrompt":"Hi"}`, 200, nil))
	cfg, _ := config.Load()
	if cfg.PlaudToken != "good" || cfg.BasePrompt != "Hi" || cfg.ObsidianVault != e.vault {
		t.Errorf("saved config = %+v", cfg)
	}
	for _, b := range bodies {
		if strings.Contains(b, "SECRET-TOKEN") || strings.Contains(b, "rejected-one") || strings.Contains(b, `"good"`) {
			t.Errorf("token leaked: %s", b)
		}
	}
	e.call("PATCH", "/v1/config", `{"obsidianVault":"/nope"}`, 400, nil)
	e.call("PATCH", "/v1/config", `{"defaultSummarizer":"nope"}`, 400, nil)
}

func TestClaudeModel(t *testing.T) {
	e := setup(t)
	j := e.create(`{"recordingIds":["a"]}`)
	e.wait(j.ID, Done)
	if slices.Contains(e.sum.in.ExtraArgs, "--model") {
		t.Errorf("default args name a model: %v", e.sum.in.ExtraArgs)
	}
	e.call("PATCH", "/v1/config", `{"claudeModel":"gpt"}`, 400, nil)
	e.call("PATCH", "/v1/config", `{"claudeModel":"opus"}`, 200, nil)
	e.start() // survives a restart
	var got struct{ ClaudeModel string }
	if e.call("GET", "/v1/config", "", 200, &got); got.ClaudeModel != "opus" {
		t.Errorf("saved model = %q", got.ClaudeModel)
	}
	e.call("POST", "/v1/jobs/"+j.ID+"/retry", "{}", 200, nil)
	e.wait(j.ID, Done)
	if i := slices.Index(e.sum.in.ExtraArgs, "--model"); i < 0 || e.sum.in.ExtraArgs[i+1] != "opus" {
		t.Errorf("args = %v, want --model opus", e.sum.in.ExtraArgs)
	}
	e.call("PATCH", "/v1/config", `{"claudeModel":""}`, 200, nil)
	if e.call("GET", "/v1/config", "", 200, &got); got.ClaudeModel != "" {
		t.Errorf("after going back to default = %q", got.ClaudeModel)
	}
}

func TestTrash(t *testing.T) {
	e := setup(t)
	note := filepath.Join(e.vault, "Planning.md")
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	idle := func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			e.srv.mu.Lock()
			id := e.srv.runningID
			e.srv.mu.Unlock()
			if id == "" {
				return
			}
		}
	}
	job := e.wait(e.create(`{"recordingIds":["a"]}`).ID, Done)
	idle()
	withNote := `{"recordingIds":["a"],"deleteNoteOf":"` + job.ID + `"}`

	// Plaud refusing leaves everything as it was, including the note. Nothing
	// can start on the recording meanwhile.
	e.plaud.trashErr = errors.New("plaud is down")
	e.plaud.onTrash = func() {
		e.call("POST", "/v1/jobs", `{"recordingIds":["a"]}`, 409, nil)
		e.call("POST", "/v1/jobs/"+job.ID+"/retry", `{}`, 409, nil)
		e.call("DELETE", "/v1/recordings", `{"recordingIds":["a"]}`, 409, nil)
	}
	e.call("DELETE", "/v1/recordings", withNote, 502, nil)
	if !exists(note) {
		t.Error("the note was deleted although Plaud refused")
	}
	e.plaud.trashErr, e.plaud.onTrash = nil, nil

	// Trashing keeps the job, so restoring brings the transcript back, and the
	// deleted note can be written again from it.
	ch := make(chan event, 9)
	e.srv.mu.Lock()
	e.srv.listeners[ch] = true
	e.srv.mu.Unlock()
	e.call("DELETE", "/v1/recordings", withNote, 200, nil)
	if exists(note) || exists(filepath.Join(e.vault, ".trash")) || !exists(e.srv.transcriptPath(job.ID)) {
		t.Error("trashing should delete the note and keep the transcript")
	}
	e.call("POST", "/v1/jobs", `{"recordingIds":["a"]}`, 400, nil)
	var trash struct{ Items []trashView }
	e.call("GET", "/v1/trash", "", 200, &trash)
	if len(trash.Items) != 1 || len(trash.Items[0].Recordings) != 1 || trash.Items[0].Recordings[0].Job.Title != "Planning" {
		t.Fatalf("trash = %+v", trash)
	}
	e.call("POST", "/v1/trash/nope/restore", `{}`, 404, nil)
	e.call("POST", "/v1/trash/n-a/restore", `{}`, 200, nil)
	e.call("GET", "/v1/jobs/"+job.ID+"/note", "", 404, nil)
	e.call("POST", "/v1/jobs/"+job.ID+"/retry", `{}`, 200, nil)
	e.wait(job.ID, Done)
	idle()
	if !exists(note) {
		t.Error("summarizing again didn't write the note")
	}
	var names []string
	for len(ch) > 0 {
		names = append(names, (<-ch).name)
	}
	if !slices.Contains(names, "trashed") || !slices.Contains(names, "restored") {
		t.Errorf("events = %v", names)
	}

	// Without asking, the note stays put, and permanent deletion leaves it
	// alone while erasing the transcript and history.
	e.call("GET", "/v1/recordings", "", 200, nil)
	e.call("DELETE", "/v1/recordings", `{"recordingIds":["a"]}`, 200, nil)
	e.plaud.trashErr = errors.New("plaud is down")
	e.call("DELETE", "/v1/trash/n-a", `{}`, 502, nil)
	e.call("GET", "/v1/jobs/"+job.ID, "", 200, nil)
	e.plaud.trashErr = nil
	e.call("DELETE", "/v1/trash/n-a", `{}`, 200, nil)
	if !exists(note) || exists(e.srv.jobDir(job.ID)) {
		t.Error("deleting for good should keep the note and erase the transcript")
	}
	e.start()
	e.call("GET", "/v1/jobs/"+job.ID, "", 404, nil)
	e.call("DELETE", "/v1/trash/n-a", `{}`, 404, nil)

	// A combined job lasts until its last recording is erased, even across restarts.
	combined := Job{ID: "combined", Recordings: []Recording{{ID: "a"}, {ID: "b"}}, State: Done, CreatedAt: time.Now()}
	if err := e.srv.store.saveJob(combined); err != nil {
		t.Fatal(err)
	}
	e.start()
	e.call("GET", "/v1/recordings", "", 200, nil)
	e.call("DELETE", "/v1/recordings", `{"recordingIds":["a","b"]}`, 200, nil)
	e.call("DELETE", "/v1/trash/n-a", `{}`, 200, nil)
	e.start()
	e.call("GET", "/v1/jobs/combined", "", 200, nil)
	e.call("DELETE", "/v1/trash/n-b", `{}`, 200, nil)
	e.call("GET", "/v1/jobs/combined", "", 404, nil)

	// A job in progress has to be cancelled first.
	e.tr.mu.Lock()
	e.tr.block = true
	e.tr.mu.Unlock()
	busy := e.create(`{"recordingIds":["b"]}`)
	e.wait(busy.ID, Transcribing)
	e.call("DELETE", "/v1/recordings", `{"recordingIds":["b"]}`, 409, nil)
	e.call("DELETE", "/v1/recordings", `{"recordingIds":[]}`, 400, nil)
	if len(e.plaud.trash) != 0 {
		t.Errorf("trash = %v", e.plaud.trash)
	}
}

func TestDeleteNote(t *testing.T) {
	e := setup(t)
	outside := filepath.Join(filepath.Dir(e.vault), "outside.md")
	for _, p := range []string{outside, filepath.Join(e.vault, "Note.md"), filepath.Join(e.vault, "Other.md")} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A missing note, no note, and a path outside the vault are left alone.
	for _, p := range []string{"Note.md", "Note.md", "", "../outside.md"} {
		if err := deleteNote(p); err != nil {
			t.Errorf("deleteNote(%q) = %v", p, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("deleted a file outside the vault")
	}
	if left, _ := os.ReadDir(e.vault); len(left) != 1 || left[0].Name() != "Other.md" {
		t.Errorf("vault = %v", left)
	}
}

func TestSkills(t *testing.T) {
	e := setup(t)
	for _, n := range []string{"notes", "other"} {
		dir := filepath.Join(e.cfg.SkillsDir, n)
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: x\ndescription: \"About "+n+"\"\n---\n"), 0o600)
	}
	if got := e.call("GET", "/v1/skills", "", 200, nil); strings.Contains(got, `"enabled":true`) || !strings.Contains(got, "notes") {
		t.Errorf("skills should start off: %s", got)
	}
	if got := e.call("PUT", "/v1/skills", `{"enabled":["notes"]}`, 200, nil); !strings.Contains(got, `{"name":"notes","description":"About notes","enabled":true}`) {
		t.Errorf("skills = %s", got)
	}
	e.wait(e.create(`{"recordingIds":["a"]}`).ID, Done)
	if _, err := os.Stat(filepath.Join(e.cfg.ClaudeSkillsDir, "notes", "SKILL.md")); err != nil {
		t.Error("enabled skill wasn't installed")
	}
	if _, err := os.Stat(filepath.Join(e.cfg.ClaudeSkillsDir, "other")); err == nil {
		t.Error("disabled skill was installed")
	}
	// Never clobber a skills folder the server didn't create.
	_ = os.Remove(filepath.Join(e.cfg.ClaudeSkillsDir, managedMarker))
	if e.srv.installSkills() == nil {
		t.Error("want refusal for an unmanaged folder")
	}
}

func TestClaudeLoginRejected(t *testing.T) {
	e := setup(t)
	e.cfg.ClaudeToken = "old"
	e.start()
	check := func(when string, want bool) {
		t.Helper()
		var st struct{ ClaudeRejected bool }
		if e.call("GET", "/v1/status", "", 200, &st); st.ClaudeRejected != want {
			t.Errorf("%s: rejected = %v, want %v", when, st.ClaudeRejected, want)
		}
	}
	summarize := func(id string, err error, want State) {
		t.Helper()
		e.sum.mu.Lock()
		e.sum.err = err
		e.sum.mu.Unlock()
		e.call("POST", "/v1/jobs/"+id+"/retry", "{}", 200, nil)
		e.wait(id, want)
	}
	check("before any run", false)
	j := e.create(`{"recordingIds":["a"]}`)
	e.wait(j.ID, Done)
	summarize(j.ID, errors.New("overloaded"), Failed)
	check("after an unrelated failure", false)
	summarize(j.ID, fmt.Errorf("claudecode: %w", summarizer.ErrLoginRejected), Failed)
	check("after a rejection", true)
	summarize(j.ID, errors.New("overloaded"), Failed)
	check("still, after an unrelated failure", true)
	e.start()
	check("after a restart with the same token", true)
	summarize(j.ID, nil, Done)
	check("after a success", false)
	summarize(j.ID, summarizer.ErrLoginRejected, Failed)
	e.cfg.ClaudeToken = "new"
	e.start()
	check("with a new token", false)
}

func TestClaudeTokenAge(t *testing.T) {
	e := setup(t)
	const day = 24 * time.Hour
	check := func(token string, age time.Duration, want bool) {
		t.Helper()
		e.cfg.ClaudeToken = token
		e.start()
		if age > 0 {
			rec := e.srv.claudeToken()
			rec.AddedAt = time.Now().Add(-age)
			if err := e.srv.store.saveSetting(claudeTokenKey, rec); err != nil {
				t.Fatal(err)
			}
			e.start() // the date must survive a restart
		}
		var st struct{ ClaudeExpiring bool }
		if e.call("GET", "/v1/status", "", 200, &st); st.ClaudeExpiring != want {
			t.Errorf("token %q aged %v: expiring = %v, want %v", token, age, st.ClaudeExpiring, want)
		}
	}
	check("first", 0, false)
	check("first", 334*day, false)
	check("first", 336*day, true)
	check("first", 400*day, true)
	check("second", 0, false) // replacing the token starts over
	check("", 400*day, false) // claude has its own login
}

func TestSavedPrompts(t *testing.T) {
	e := setup(t)
	if got := e.call("GET", "/v1/prompts", "", 200, nil); !strings.Contains(got, `"items":[]`) {
		t.Errorf("empty list = %s", got)
	}
	var got struct{ Items []Prompt }
	e.call("POST", "/v1/prompts", `{"name":"standup","text":"Be brief"}`, 200, nil)
	e.call("POST", "/v1/prompts", `{"name":"Client call","text":"List asks"}`, 200, &got)
	if len(got.Items) != 2 || got.Items[0].Name != "Client call" || got.Items[0].ID == "" {
		t.Fatalf("prompts = %+v", got)
	}
	id := got.Items[1].ID
	e.call("POST", "/v1/prompts", `{"name":"STANDUP","text":"x"}`, 409, nil)
	e.call("POST", "/v1/prompts", `{"name":" ","text":"x"}`, 400, nil)
	e.call("PUT", "/v1/prompts/nope", `{"name":"n","text":"x"}`, 404, nil)
	e.call("PUT", "/v1/prompts/"+id, `{"name":"Standup","text":"Briefer"}`, 200, &got)
	if got.Items[1].ID != id || got.Items[1].Text != "Briefer" {
		t.Errorf("after edit = %+v", got)
	}
	e.call("DELETE", "/v1/prompts/"+id, "{}", 200, nil)
	e.start() // survives a restart
	if e.call("GET", "/v1/prompts", "", 200, &got); len(got.Items) != 1 {
		t.Errorf("after delete and restart = %+v", got)
	}
}

func TestRequestGuards(t *testing.T) {
	e := setup(t)
	for _, tc := range []struct {
		auth, ctype string
		want        int
	}{
		{"", "application/json", 401}, {"Bearer wrong", "application/json", 401},
		{"Bearer " + testToken, "text/plain", 415}, {"Bearer " + testToken, "application/json", 400},
	} {
		r := httptest.NewRequest("POST", "/v1/jobs", strings.NewReader("{}"))
		r.Header.Set("Authorization", tc.auth)
		r.Header.Set("Content-Type", tc.ctype)
		r.AddCookie(e.session)
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%+v: got %d", tc, w.Code)
		}
	}
}

func TestSignIn(t *testing.T) {
	e := setup(t)
	bare := &http.Cookie{Name: sessionCookie, Value: "made-up"}
	for _, c := range []*http.Cookie{nil, bare} {
		for _, p := range []string{"status", "recordings", "jobs", "jobs/x/note", "events", "prompts", "skills", "config", "nope"} {
			if w := e.do("GET", "/v1/"+p, "", c); w.Code != 401 || !strings.Contains(w.Body.String(), "signed_out") {
				t.Errorf("signed out GET %s: %d %s", p, w.Code, w.Body)
			}
		}
		if w := e.do("PATCH", "/v1/config", `{"basePrompt":"x"}`, c); w.Code != 401 {
			t.Errorf("signed out PATCH: %d", w.Code)
		}
	}
	if c := e.signIn("wrong", 403); c != nil {
		t.Error("a wrong password set a cookie")
	}
	if c := e.session; !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie = %+v", c)
	}
	e.srv.signInMu.Lock() // another password is being checked
	e.signIn(testPassword, 429)
	e.srv.signInMu.Unlock()

	// Signing out ends that session only, on the server too.
	other := e.signIn(testPassword, 200)
	if w := e.do("DELETE", "/v1/session", "{}", other); w.Code != 200 {
		t.Errorf("sign out: %d", w.Code)
	}
	if w := e.do("GET", "/v1/jobs", "", other); w.Code != 401 {
		t.Errorf("after sign out: %d", w.Code)
	}
	e.start() // the remaining session survives a restart
	e.call("GET", "/v1/jobs", "", 200, nil)

	id := e.srv.sessionID(e.session.Value)
	e.srv.sessions[id] = time.Now().Add(-time.Second)
	if w := e.do("GET", "/v1/jobs", "", e.session); w.Code != 401 {
		t.Errorf("expired session: %d", w.Code)
	}
	e.srv.sessions[id] = time.Now().Add(time.Hour)
	e.cfg.Password = "a new password"
	e.start()
	if w := e.do("GET", "/v1/jobs", "", e.session); w.Code != 401 {
		t.Errorf("session from the old password: %d", w.Code)
	}
	e.cfg.Password = "7 chars"
	if _, err := New(context.Background(), e.cfg); err == nil {
		t.Error("a 7-character password was accepted")
	}
	e.cfg.Password = "8 chars!"
	e.start()
}

func TestLocateNote(t *testing.T) {
	root := t.TempDir()
	vault := filepath.Join(root, "vault")
	_ = os.MkdirAll(filepath.Join(vault, ".trash"), 0o700)
	write := func(p string, age time.Duration) string {
		_ = os.WriteFile(p, nil, 0o600)
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
		return p
	}
	outside := write(filepath.Join(root, "secret.md"), 0)
	old := write(filepath.Join(vault, "old.md"), time.Hour)
	write(filepath.Join(vault, ".trash", "x.md"), 0)
	start := time.Now()
	for _, p := range []string{"", outside, "../secret.md", old} {
		if got := locateNote(vault, p, start); got != "" {
			t.Errorf("locateNote(%q) = %q, want none", p, got)
		}
	}
	_ = os.Symlink(outside, filepath.Join(vault, "link.md"))
	if got := locateNote(vault, filepath.Join(vault, "link.md"), start); got != "" {
		t.Errorf("symlink out of the vault = %q", got)
	}
	n := write(filepath.Join(vault, "new.md"), 0)
	for _, p := range []string{n, "new.md", "", outside} {
		if got := locateNote(vault, p, start); got != "new.md" {
			t.Errorf("locateNote(%q) = %q", p, got)
		}
	}
}

func TestEvents(t *testing.T) {
	e := setup(t)
	ts := httptest.NewServer(e.h)
	defer ts.Close()
	req, _ := http.NewRequest("GET", ts.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.AddCookie(e.session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Scan() // ": connected", so the listener is registered
	e.create(`{"recordingIds":["a"]}`)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "data: ") && strings.Contains(sc.Text(), `"state":"done"`) {
			return
		}
	}
	t.Error("stream ended before the job finished")
}
