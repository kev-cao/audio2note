// Package runner is the small HTTP service that runs natively on the Mac and
// gives the containerized API server access to MacWhisper, whose `mw` CLI
// can't run in a Linux container. It accepts audio and returns the transcript,
// so no file paths cross the container boundary.
package runner

import (
	"audio2note/internal/transcriber"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Header must be present on every request. Browsers can't add a custom header
// cross-origin without a CORS preflight (which this service never grants), so
// it keeps web pages open on the Mac from driving the runner.
const Header = "X-Audio2note-Runner"

const speakersFlag = "--speakers"

var extRegex = regexp.MustCompile(`^\.[a-z0-9]{1,5}$`)

// Handler serves GET /healthz and POST /transcribe using t. One transcription
// runs at a time; later requests wait their turn. check reports whether t's
// underlying tool is usable.
func Handler(t transcriber.Transcriber, check func(context.Context) error) http.Handler {
	turn := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if err := check(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("POST /transcribe", func(w http.ResponseWriter, r *http.Request) {
		ext := r.URL.Query().Get("ext")
		if !extRegex.MatchString(ext) {
			http.Error(w, "ext must be a file extension such as .mp3", http.StatusBadRequest)
			return
		}
		dir, err := os.MkdirTemp("", "audio2note-runner-*")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer os.RemoveAll(dir)
		in := transcriber.Input{
			AudioFile:  filepath.Join(dir, "audio"+ext),
			OutputFile: filepath.Join(dir, "transcript.json"),
		}
		if r.URL.Query().Get("speakers") == "1" {
			in.ExtraArgs = []string{speakersFlag}
		}
		if err := writeFile(in.AudioFile, r.Body); err != nil {
			http.Error(w, "receive audio: "+err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case turn <- struct{}{}:
			defer func() { <-turn }()
		case <-r.Context().Done():
			return
		}
		start := time.Now()
		if err := t.Transcribe(r.Context(), in); err != nil {
			log.Printf("transcription failed after %s: %v", time.Since(start).Round(time.Second), err)
			http.Error(w, fmt.Sprintf("%s: %v", t.Name(), err), http.StatusBadGateway)
			return
		}
		out, err := os.ReadFile(in.OutputFile)
		if err != nil || !json.Valid(out) {
			http.Error(w, t.Name()+" didn't produce a valid JSON transcript", http.StatusBadGateway)
			return
		}
		log.Printf("transcribed in %s", time.Since(start).Round(time.Second))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(Header) == "" {
			http.Error(w, "missing "+Header+" header", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeFile(path string, r io.Reader) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}

// Client is a transcriber.Transcriber that sends audio to a runner.
type Client struct{ BaseURL string }

func (Client) Name() string { return "runner" }

// Transcribe honors only the --speakers extra arg; the runner deliberately
// doesn't accept arbitrary CLI flags.
func (c Client) Transcribe(ctx context.Context, in transcriber.Input) error {
	f, err := os.Open(in.AudioFile)
	if err != nil {
		return err
	}
	defer f.Close()
	q := url.Values{"ext": {strings.ToLower(filepath.Ext(in.AudioFile))}}
	for _, a := range in.ExtraArgs {
		if a == speakersFlag {
			q.Set("speakers", "1")
		}
	}
	resp, err := c.do(ctx, "POST", "/transcribe?"+q.Encode(), f)
	if err != nil {
		return fmt.Errorf("the transcription service on the Mac isn't responding: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return responseError(resp)
	}
	return writeFile(in.OutputFile, resp.Body)
}

// Check reports whether the runner is up and its transcriber usable.
func (c Client) Check(ctx context.Context) error {
	resp, err := c.do(ctx, "GET", "/healthz", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return responseError(resp)
	}
	return nil
}

func (c Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(Header, "1")
	return http.DefaultClient.Do(req)
}

func responseError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
	return errors.New(strings.TrimSpace(string(b)))
}
