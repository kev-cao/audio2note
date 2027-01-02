package plaud

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// detailJSON builds a /file-app/v4/files/detail response body.
func detailJSON(nodeID string, versionMS int64, objects []map[string]any) string {
	b, _ := json.Marshal(map[string]any{
		"status": 0,
		"data": map[string]any{
			"node":    map[string]any{"node_id": nodeID, "version_ms": versionMS},
			"objects": objects,
		},
	})
	return string(b)
}

func TestListFiles_ParsesAndSendsAuth(t *testing.T) {
	var gotAuth string
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/recordings/all", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"status":0,"data":{"items":[
			{"file_id":"of_abc123","name":"meeting","duration_ms":226000,"created_at_show_ms":1796932954000},
			{"file_id":"of_def456","name":"standup","duration_ms":1500}
		],"next_cursor":""}}`))
	})
	h.HandleFunc("/file-app/v4/files/detail/of_abc123", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc123", 1, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_abc123.mp3?sig=1", "mime_type": "audio/mpeg"},
			{"object_type": "TRANSCRIPT", "content_url": "https://s3.example/trans.gz"},
		})))
	})
	h.HandleFunc("/file-app/v4/files/detail/of_def456", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_def456", 1, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_def456.ogg?sig=2", "mime_type": "audio/ogg"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("test-token", ts.URL)
	files, err := c.ListFiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "bearer test-token" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "bearer test-token")
	}
	if len(files) != 2 {
		t.Fatalf("got %d files, want 2", len(files))
	}
	if files[0].ID != "of_abc123" || files[0].Filename != "meeting" {
		t.Errorf("files[0] = %+v", files[0])
	}
	if want := time.UnixMilli(1796932954000); !files[0].CreatedAt.Equal(want) || !files[1].CreatedAt.IsZero() {
		t.Errorf("CreatedAt = %v, %v; want %v and zero", files[0].CreatedAt, files[1].CreatedAt, want)
	}
	if files[0].Extension != ".mp3" {
		t.Errorf("files[0].Extension = %q, want %q", files[0].Extension, ".mp3")
	}
	if !files[0].HasTranscript {
		t.Errorf("files[0].HasTranscript = false, want true")
	}
	if files[1].Extension != ".ogg" {
		t.Errorf("files[1].Extension = %q, want %q", files[1].Extension, ".ogg")
	}
	if files[1].HasTranscript {
		t.Errorf("files[1].HasTranscript = true, want false")
	}
	if want := 226000 * time.Millisecond; files[0].Duration != want {
		t.Errorf("files[0].Duration = %v, want %v", files[0].Duration, want)
	}
	if want := 1500 * time.Millisecond; files[1].Duration != want {
		t.Errorf("files[1].Duration = %v, want %v", files[1].Duration, want)
	}
}

func TestListPage_ReturnsPageAndCursor(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/recordings/all", func(w http.ResponseWriter, r *http.Request) {
		if c := r.URL.Query().Get("cursor"); c != "CUR1" {
			t.Errorf("cursor = %q, want CUR1", c)
		}
		_, _ = w.Write([]byte(`{"status":0,"data":{"items":[
			{"file_id":"of_9","name":"nine","duration_ms":9000}
		],"next_cursor":"CUR2"}}`))
	})
	h.HandleFunc("/file-app/v4/files/detail/of_9", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_9", 1, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_9.ogg", "mime_type": "audio/ogg"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	files, next, err := c.ListPage(context.Background(), "CUR1")
	if err != nil {
		t.Fatal(err)
	}
	if next != "CUR2" {
		t.Errorf("nextCursor = %q, want CUR2", next)
	}
	if len(files) != 1 || files[0].ID != "of_9" || files[0].Extension != ".ogg" {
		t.Errorf("files = %+v", files)
	}
}

func TestListFiles_Paginates(t *testing.T) {
	var cursors []string
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/recordings/all", func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		cursors = append(cursors, cursor)
		switch cursor {
		case "":
			_, _ = w.Write([]byte(`{"status":0,"data":{"items":[
				{"file_id":"of_1","name":"one","duration_ms":1000}
			],"next_cursor":"CUR2"}}`))
		case "CUR2":
			_, _ = w.Write([]byte(`{"status":0,"data":{"items":[
				{"file_id":"of_2","name":"two","duration_ms":2000}
			],"next_cursor":""}}`))
		default:
			t.Errorf("unexpected cursor %q", cursor)
		}
	})
	for _, id := range []string{"of_1", "of_2"} {
		h.HandleFunc("/file-app/v4/files/detail/"+id, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(detailJSON("on_"+id, 1, []map[string]any{
				{"object_type": "AUDIO", "content_url": "https://s3.example/" + id + ".ogg", "mime_type": "audio/ogg"},
			})))
		})
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	files, err := c.ListFiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("got %d files across pages, want 2", len(files))
	}
	if files[0].ID != "of_1" || files[1].ID != "of_2" {
		t.Errorf("files = %q, %q; want of_1, of_2", files[0].ID, files[1].ID)
	}
	if len(cursors) != 2 || cursors[0] != "" || cursors[1] != "CUR2" {
		t.Errorf("cursors requested = %q, want [\"\", \"CUR2\"]", cursors)
	}
}

func TestListFiles_NonZeroStatusErrors(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/recordings/all", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":401,"msg":"auth failed"}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	_, err := c.ListFiles(context.Background())
	if err == nil {
		t.Fatal("expected error on non-zero status")
	}
	if !strings.Contains(err.Error(), "auth failed") {
		t.Errorf("err should mention 'auth failed', got %v", err)
	}
}

func TestDownloadRecording_NoAuthOnS3(t *testing.T) {
	var s3SawAuth string
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s3SawAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("FAKE_AUDIO_BYTES"))
	}))
	defer s3.Close()

	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc123", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc123", 1, []map[string]any{
			{"object_type": "AUDIO", "content_url": s3.URL + "/audio.mp3?sig=xyz", "mime_type": "audio/mpeg"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("test-token", ts.URL)
	dest := filepath.Join(t.TempDir(), "out.mp3")
	got, err := c.DownloadRecording(context.Background(), "of_abc123", dest)
	if err != nil {
		t.Fatal(err)
	}
	wantAbs, _ := filepath.Abs(dest)
	if got != wantAbs {
		t.Errorf("returned path = %q, want %q", got, wantAbs)
	}
	if s3SawAuth != "" {
		t.Errorf("S3 saw Authorization header %q; should be empty", s3SawAuth)
	}
	data, _ := os.ReadFile(dest)
	if string(data) != "FAKE_AUDIO_BYTES" {
		t.Errorf("file contents = %q, want %q", data, "FAKE_AUDIO_BYTES")
	}
}

func TestGetDetail_ParsesNodeAndObjects(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc", 42, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_abc.ogg?x=1", "mime_type": "audio/ogg"},
			{"object_type": "TRANSCRIPT", "content_url": "https://s3.example/trans.gz"},
			{"object_type": "OUTLINE", "content_url": "https://s3.example/outline"},
			{"object_type": "MARK_MEMO", "content_url": "https://s3.example/hl"},
			{"object_type": "SUMMARY", "content_url": "https://s3.example/sum"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	d, err := c.getDetail(context.Background(), "of_abc")
	if err != nil {
		t.Fatal(err)
	}
	if d.nodeID != "on_f_abc" {
		t.Errorf("nodeID = %q, want on_f_abc", d.nodeID)
	}
	if d.version != 42 {
		t.Errorf("version = %d, want 42", d.version)
	}
	if d.extension != ".ogg" {
		t.Errorf("extension = %q, want .ogg", d.extension)
	}
	if d.transcriptURL != "https://s3.example/trans.gz" {
		t.Errorf("transcriptURL = %q", d.transcriptURL)
	}
	if d.highlightsURL != "https://s3.example/hl" {
		t.Errorf("highlightsURL = %q", d.highlightsURL)
	}
}

func TestDownloadTranscript_DecompressesAndNormalizes(t *testing.T) {
	// Plaud stores the transcript gzipped with the spoken text under "content".
	plaud := []byte(`[{"speaker":"Speaker 1","content":"hello","start_time":0},{"speaker":"Speaker 2","content":"hi","start_time":10}]`)

	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gw := gzip.NewWriter(w)
		_, _ = gw.Write(plaud)
		_ = gw.Close()
	}))
	defer s3.Close()

	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc", 1, []map[string]any{
			{"object_type": "TRANSCRIPT", "content_url": s3.URL + "/trans.json.gz"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	dest := filepath.Join(t.TempDir(), "trans.json")
	got, err := c.DownloadTranscript(context.Background(), "of_abc", dest)
	if err != nil {
		t.Fatal(err)
	}
	wantAbs, _ := filepath.Abs(dest)
	if got != wantAbs {
		t.Errorf("returned path = %q, want %q", got, wantAbs)
	}

	var segs []map[string]json.RawMessage
	data, _ := os.ReadFile(dest)
	if err := json.Unmarshal(data, &segs); err != nil {
		t.Fatalf("output is not a JSON array of segments: %v", err)
	}
	if len(segs) != 2 {
		t.Fatalf("got %d segments, want 2", len(segs))
	}
	if _, ok := segs[0]["content"]; ok {
		t.Errorf("segment still has 'content' key; should be renamed to 'text'")
	}
	var text string
	if err := json.Unmarshal(segs[0]["text"], &text); err != nil || text != "hello" {
		t.Errorf("segs[0].text = %q (err %v), want %q", text, err, "hello")
	}
	if _, ok := segs[0]["speaker"]; !ok {
		t.Errorf("segment lost its 'speaker' key")
	}
	if _, ok := segs[0]["start_time"]; !ok {
		t.Errorf("segment lost its 'start_time' key")
	}
}

func TestDownloadTranscript_NoTranscriptErrors(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc", 1, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_abc.ogg", "mime_type": "audio/ogg"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	_, err := c.DownloadTranscript(context.Background(), "of_abc", filepath.Join(t.TempDir(), "x.json"))
	if err == nil || !strings.Contains(err.Error(), "no transcript") {
		t.Errorf("want 'no transcript' error, got %v", err)
	}
}

func TestGetHighlights_ExtractsTimestamps(t *testing.T) {
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"timestamp":961640,"title":"first","content":"..."},
			{"timestamp":1650820,"title":"second"},
			{"timestamp":1892040}
		]`))
	}))
	defer s3.Close()

	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc", 1, []map[string]any{
			{"object_type": "MARK_MEMO", "content_url": s3.URL + "/hl"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	hl, err := c.GetHighlights(context.Background(), "of_abc")
	if err != nil {
		t.Fatal(err)
	}
	want := []Highlight{
		Highlight(961640 * time.Millisecond),
		Highlight(1650820 * time.Millisecond),
		Highlight(1892040 * time.Millisecond),
	}
	if len(hl) != len(want) {
		t.Fatalf("got %d highlights, want %d", len(hl), len(want))
	}
	for i, h := range hl {
		if h != want[i] {
			t.Errorf("hl[%d] = %v, want %v", i, time.Duration(h), time.Duration(want[i]))
		}
	}
}

func TestGetHighlights_MissingURLReturnsEmpty(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc", 1, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_abc.ogg", "mime_type": "audio/ogg"},
		})))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	hl, err := c.GetHighlights(context.Background(), "of_abc")
	if err != nil {
		t.Fatal(err)
	}
	if hl != nil {
		t.Errorf("want nil highlights, got %v", hl)
	}
}

func TestValidate_OK(t *testing.T) {
	var gotAuth, gotPath string
	h := http.NewServeMux()
	h.HandleFunc("/user-app/profile/workspace/me", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"status":0,"data":{"basic":{}}}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("real-token", ts.URL)
	if err := c.Validate(context.Background()); err != nil {
		t.Fatalf("Validate err = %v", err)
	}
	if gotAuth != "bearer real-token" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "bearer real-token")
	}
	if gotPath != "/user-app/profile/workspace/me" {
		t.Errorf("path = %q", gotPath)
	}
}

func TestValidate_Unauthorized(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/user-app/profile/workspace/me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":401,"msg":"unauthorized"}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("expired-token", ts.URL)
	err := c.Validate(context.Background())
	if err == nil {
		t.Fatal("expected error on 401")
	}
}

func TestValidate_NonZeroStatus(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/user-app/profile/workspace/me", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":1,"msg":"token expired"}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("expired-token", ts.URL)
	err := c.Validate(context.Background())
	if err == nil {
		t.Fatal("expected error on non-zero envelope status")
	}
	if !strings.Contains(err.Error(), "token expired") {
		t.Errorf("err should include 'token expired', got %v", err)
	}
}

func TestRenameFile_PATCHWithExpectedBody(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotContentType string
	var gotBody map[string]any
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc123", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc123", 1793046847621, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_abc123.ogg", "mime_type": "audio/ogg"},
		})))
	})
	h.HandleFunc("/file-app/v4/nodes/rename/on_f_abc123", func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"status":0,"data":{}}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("test-token", ts.URL)
	if err := c.RenameFile(context.Background(), "of_abc123", "Quarterly review"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PATCH" {
		t.Errorf("method = %q, want PATCH", gotMethod)
	}
	if gotPath != "/file-app/v4/nodes/rename/on_f_abc123" {
		t.Errorf("path = %q, want /file-app/v4/nodes/rename/on_f_abc123", gotPath)
	}
	if gotAuth != "bearer test-token" {
		t.Errorf("auth header = %q", gotAuth)
	}
	if gotContentType != "application/json" {
		t.Errorf("content-type = %q, want application/json", gotContentType)
	}
	if gotBody["name"] != "Quarterly review" {
		t.Errorf("body.name = %v, want %q", gotBody["name"], "Quarterly review")
	}
	// JSON numbers decode to float64; version_ms fits exactly in float64.
	if v, _ := gotBody["origin_version"].(float64); int64(v) != 1793046847621 {
		t.Errorf("body.origin_version = %v, want 1793046847621 (full body: %+v)", gotBody["origin_version"], gotBody)
	}
}

func TestRenameFile_PropagatesAPIError(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/file-app/v4/files/detail/of_abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(detailJSON("on_f_abc", 1, []map[string]any{
			{"object_type": "AUDIO", "content_url": "https://s3.example/of_abc.ogg", "mime_type": "audio/ogg"},
		})))
	})
	h.HandleFunc("/file-app/v4/nodes/rename/on_f_abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":1,"msg":"rename denied"}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	c := newAPIClient("t", ts.URL)
	err := c.RenameFile(context.Background(), "of_abc", "anything")
	if err == nil || !strings.Contains(err.Error(), "rename denied") {
		t.Errorf("want 'rename denied' error, got %v", err)
	}
}

func TestTrashFiles(t *testing.T) {
	var sent string
	failed := `[{"node_id":"on_b","error_code":"-1800311","error_message":"node not found"}]`
	h := http.NewServeMux()
	h.HandleFunc("GET /file-app/v4/files/detail/{id}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "gone":
			_, _ = w.Write([]byte(`{"status":-1800311,"msg":"file not found"}`))
		default:
			_, _ = w.Write([]byte(detailJSON("on_"+r.PathValue("id"), 42, nil)))
		}
	})
	h.HandleFunc("DELETE /file-app/v4/nodes/trash", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		_, _ = w.Write([]byte(`{"status":0,"data":{"items":[],"failed":` + failed + `}}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()
	c := newAPIClient("t", ts.URL)

	// Recordings that are already gone don't get in the way.
	if err := c.TrashFiles(context.Background(), []ID{"a", "gone", "b"}); err != nil {
		t.Fatal(err)
	}
	if want := `{"enable_move_parent_to_trash":true,"items":[{"node_id":"on_a","origin_version":42},{"node_id":"on_b","origin_version":42}]}`; sent != want {
		t.Errorf("sent %s, want %s", sent, want)
	}
	sent = ""
	if err := c.TrashFiles(context.Background(), []ID{"gone"}); err != nil || sent != "" {
		t.Errorf("only a missing recording: err = %v, sent %q", err, sent)
	}
	// Plaud answers with success even when an item fails.
	failed = `[{"node_id":"on_a","error_code":"-1800313","error_message":"version conflict"}]`
	if err := c.TrashFiles(context.Background(), []ID{"a"}); err == nil || !strings.Contains(err.Error(), "version conflict") {
		t.Errorf("err = %v, want version conflict", err)
	}
}

func TestTrashPage(t *testing.T) {
	var calls []string
	failed := `[]`
	h := http.NewServeMux()
	h.HandleFunc("GET /file-app/v4/folders/content", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("scope") != "trash" {
			t.Errorf("query = %v", q)
		}
		body := map[string]string{
			"":       `{"items":[{"node_id":"wrap","name":"Wrapper","trashed_at_ms":1000,"version_ms":7}],"next_cursor":"p2"}`,
			"p2":     `{"items":[{"node_id":"folder","name":"Trip","trashed_at_ms":2000,"version_ms":8}]}`,
			"wrap":   `{"items":[{"node_id":"n1","file_id":"f1","name":"Call","duration_ms":5000,"created_at_show_ms":500}]}`,
			"folder": `{"items":[{"node_id":"wrap2"},{"node_id":"n3","file_id":"f3","name":"Loose"}]}`,
			"wrap2":  `{"items":[{"node_id":"n2","file_id":"f2","name":"Nested"}]}`,
		}[q.Get("node_id")+q.Get("cursor")]
		_, _ = w.Write([]byte(`{"status":0,"data":` + body + `}`))
	})
	h.HandleFunc("/file-app/v4/nodes/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.Path+" "+string(b))
		_, _ = w.Write([]byte(`{"status":0,"data":{"failed":` + failed + `}}`))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()
	c, ctx := newAPIClient("t", ts.URL), context.Background()

	items, err := c.ListTrash(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	folder, wrap := items[0], items[1] // latest first
	if folder.Name != "Trip" || len(folder.Files) != 2 || folder.Files[0].ID != "f2" || folder.Files[1].ID != "f3" {
		t.Errorf("folder = %+v", folder)
	}
	if wrap.Version != 7 || len(wrap.Files) != 1 || wrap.Files[0].Duration != 5*time.Second || wrap.Files[0].CreatedAt.UnixMilli() != 500 {
		t.Errorf("wrapper = %+v", wrap)
	}
	if err := errors.Join(c.RestoreTrash(ctx, wrap), c.DeleteTrash(ctx, folder)); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /file-app/v4/nodes/restore {"items":[{"node_id":"wrap","origin_version":7}]}`,
		`DELETE /file-app/v4/nodes/delete {"items":[{"node_id":"folder","origin_version":8}]}`,
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %q", calls)
	}
	// Something already gone counts as deleted, but not as restored.
	failed = `[{"node_id":"wrap","error_code":"-1800311","error_message":"node not found"}]`
	if err := c.DeleteTrash(ctx, wrap); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := c.RestoreTrash(ctx, wrap); err == nil {
		t.Error("restoring something missing succeeded")
	}
}

// trashServer acts like Plaud's trash: recordings sit in wrapper folders, and
// "shared" is a folder holding two.
type trashServer struct {
	mu      sync.Mutex
	library []string
	trash   map[string][]string // folder → recordings
	lag     int                 // trash listings before a new item shows up
	fail    string              // folder that can't be deleted
	deleted []string
}

func (s *trashServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var req struct {
		Items []struct {
			NodeID string `json:"node_id"`
		}
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	id := path.Base(r.URL.Path)
	failed := ""
	switch {
	case strings.Contains(r.URL.Path, "/files/detail/"):
		if !slices.Contains(s.library, id) {
			_, _ = w.Write([]byte(`{"status":-1800311,"msg":"file not found"}`))
			return
		}
		_, _ = w.Write([]byte(detailJSON("on_"+id, 1, nil)))
		return
	case id == "content":
		var items []string
		if folder := r.URL.Query().Get("node_id"); folder != "" {
			for _, f := range s.trash[folder] {
				items = append(items, fmt.Sprintf(`{"node_id":"on_%s","file_id":"%s"}`, f, f))
			}
		} else if s.lag > 0 && len(s.library) == 0 {
			s.lag--
		} else {
			for folder := range s.trash {
				items = append(items, fmt.Sprintf(`{"node_id":"%s"}`, folder))
			}
		}
		_, _ = fmt.Fprintf(w, `{"status":0,"data":{"items":[%s]}}`, strings.Join(items, ","))
		return
	case id == "trash":
		for _, it := range req.Items {
			f := strings.TrimPrefix(it.NodeID, "on_")
			s.library = slices.DeleteFunc(s.library, func(x string) bool { return x == f })
			s.trash["wrap-"+f] = []string{f}
		}
	case id == "delete":
		for _, it := range req.Items {
			if it.NodeID == s.fail {
				failed = fmt.Sprintf(`{"node_id":"%s","error_code":"-1800313","error_message":"version conflict"}`, it.NodeID)
				continue
			}
			s.deleted = append(s.deleted, it.NodeID)
			delete(s.trash, it.NodeID)
		}
	}
	_, _ = fmt.Fprintf(w, `{"status":0,"data":{"failed":[%s]}}`, failed)
}

func TestDeleteFiles(t *testing.T) {
	trashPoll = time.Millisecond
	for _, tc := range []struct {
		name      string
		lag       int
		fail      string
		ids, gone []ID
		deleted   []string
		err       string
	}{
		{name: "everywhere", ids: []ID{"live", "trashed", "missing"}, gone: []ID{"live", "missing", "trashed"}, deleted: []string{"wrap-live", "wrap-trashed"}},
		{name: "slow trash", lag: 2, ids: []ID{"live"}, gone: []ID{"live"}, deleted: []string{"wrap-live"}},
		{name: "never in the trash", lag: 99, ids: []ID{"live"}, err: "isn't listed"},
		{name: "one refused", fail: "wrap-trashed", ids: []ID{"live", "trashed"}, gone: []ID{"live"}, deleted: []string{"wrap-live"}, err: "version conflict"},
		{name: "others in the folder", ids: []ID{"shared1"}, err: "other recordings"},
		{name: "whole folder", ids: []ID{"shared1", "shared2"}, gone: []ID{"shared1", "shared2"}, deleted: []string{"shared"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &trashServer{library: []string{"live"}, lag: tc.lag, fail: tc.fail,
				trash: map[string][]string{"wrap-trashed": {"trashed"}, "shared": {"shared1", "shared2"}}}
			ts := httptest.NewServer(s)
			defer ts.Close()
			gone, err := newAPIClient("t", ts.URL).DeleteFiles(context.Background(), tc.ids)
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("err = %v, want %q", err, tc.err)
			}
			slices.Sort(gone)
			slices.Sort(s.deleted)
			if !slices.Equal(gone, tc.gone) || !slices.Equal(s.deleted, tc.deleted) {
				t.Errorf("gone = %v, deleted = %v", gone, s.deleted)
			}
		})
	}
}

func TestExpiredToken(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":-419,"msg":"workspace token expired"}`))
	}))
	defer ts.Close()
	var he *HTTPError
	if err := newAPIClient("t", ts.URL).Validate(context.Background()); !errors.As(err, &he) || he.Status != 401 {
		t.Errorf("err = %v, want a 401", err)
	}
}

func TestNewClient_NoToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, err := NewClient()
	if err == nil {
		t.Fatal("expected error when no token saved")
	}
	if !errors.Is(err, ErrMissing) {
		t.Errorf("err should wrap ErrMissing, got %v", err)
	}
}
