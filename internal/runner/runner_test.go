package runner

import (
	"audio2note/internal/transcriber"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fakeTranscriber struct {
	got   transcriber.Input
	audio string
	out   string
	err   error
}

func (*fakeTranscriber) Name() string { return "fake" }
func (f *fakeTranscriber) Transcribe(_ context.Context, in transcriber.Input) error {
	b, _ := os.ReadFile(in.AudioFile)
	f.got, f.audio = in, string(b)
	if f.err != nil {
		return f.err
	}
	return os.WriteFile(in.OutputFile, []byte(f.out), 0o600)
}

func ok(context.Context) error { return nil }

func input(t *testing.T) transcriber.Input {
	dir := t.TempDir()
	in := transcriber.Input{AudioFile: filepath.Join(dir, "a.OGG"), OutputFile: filepath.Join(dir, "t.json")}
	if err := os.WriteFile(in.AudioFile, []byte("AUDIO"), 0o600); err != nil {
		t.Fatal(err)
	}
	return in
}

func TestRoundTrip(t *testing.T) {
	f := &fakeTranscriber{out: `{"segments":[]}`}
	ts := httptest.NewServer(Handler(f, ok))
	defer ts.Close()
	in := input(t)
	in.ExtraArgs = []string{"--speakers", "--model=evil"}
	if err := (Client{ts.URL}).Transcribe(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(in.OutputFile); string(got) != f.out {
		t.Errorf("transcript = %q", got)
	}
	if f.audio != "AUDIO" || filepath.Ext(f.got.AudioFile) != ".ogg" {
		t.Errorf("audio = %q, path = %q", f.audio, f.got.AudioFile)
	}
	if !slices.Equal(f.got.ExtraArgs, []string{"--speakers"}) {
		t.Errorf("ExtraArgs = %v, want only --speakers", f.got.ExtraArgs)
	}
	if _, err := os.Stat(f.got.AudioFile); !os.IsNotExist(err) {
		t.Error("runner left the audio behind")
	}
}

func TestErrorsReachCaller(t *testing.T) {
	f := &fakeTranscriber{err: errors.New("app not running")}
	ts := httptest.NewServer(Handler(f, func(context.Context) error { return errors.New("no mw") }))
	defer ts.Close()
	c := Client{ts.URL}
	if err := c.Transcribe(context.Background(), input(t)); err == nil || !strings.Contains(err.Error(), "app not running") {
		t.Errorf("Transcribe err = %v", err)
	}
	if err := c.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "no mw") {
		t.Errorf("Check err = %v", err)
	}
	f.err, f.out = nil, "not json"
	if err := c.Transcribe(context.Background(), input(t)); err == nil {
		t.Error("want error for invalid JSON")
	}
}

func TestRejectsBadRequests(t *testing.T) {
	h := Handler(&fakeTranscriber{out: "{}"}, ok)
	for _, tc := range []struct {
		url, header string
		want        int
	}{
		{"/transcribe?ext=.mp3", "", http.StatusForbidden},
		{"/transcribe?ext=/../x", "1", http.StatusBadRequest},
		{"/transcribe?ext=.mp3", "1", http.StatusOK},
	} {
		r := httptest.NewRequest("POST", tc.url, strings.NewReader("x"))
		if tc.header != "" {
			r.Header.Set(Header, tc.header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s header=%q: %d, want %d", tc.url, tc.header, w.Code, tc.want)
		}
	}
}
