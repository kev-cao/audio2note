package claudecode

import (
	"audio2note/internal/summarizer"
	"errors"
	"strings"
	"testing"
)

// Realistic shape excerpted from `claude -p --output-format json
// --json-schema '...'` runs. The single blob carries the final assistant
// text in `result` and the schema-validated payload in `structured_output`.
const sampleResult = `{"type":"result","subtype":"success","is_error":false,"result":"Wrote summary to notes.md","structured_output":{"title":"Quarterly Planning Sync"}}`

func TestParseResult_ExtractsTitleAndText(t *testing.T) {
	text, title := parseResult([]byte(sampleResult))
	if title != "Quarterly Planning Sync" {
		t.Errorf("title = %q, want %q", title, "Quarterly Planning Sync")
	}
	if text != "Wrote summary to notes.md" {
		t.Errorf("text = %q, want %q", text, "Wrote summary to notes.md")
	}
}

func TestParseResult_MissingTitleReturnsEmpty(t *testing.T) {
	// Missing structured_output entirely (e.g. agent never called the
	// schema'd output tool) — should not panic, just return "".
	body := `{"type":"result","subtype":"success","is_error":false,"result":"done"}`
	text, title := parseResult([]byte(body))
	if title != "" {
		t.Errorf("missing title should be empty; got %q", title)
	}
	if text != "done" {
		t.Errorf("text = %q, want %q", text, "done")
	}
}

func TestParseResult_UnparseableReturnsZero(t *testing.T) {
	text, title := parseResult([]byte("this is not JSON"))
	if title != "" || text != "" {
		t.Errorf("unparseable body should return (\"\",\"\"); got (%q, %q)", text, title)
	}
}

// TestRunError_IncludesResultText verifies that a failed run's error carries
// the message claude put in its JSON result blob and still wraps the
// underlying error.
func TestRunError_IncludesResultText(t *testing.T) {
	exitErr := errors.New("exit status 1")
	body := `{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}`

	err := runError(exitErr, []byte(body))
	if !strings.Contains(err.Error(), "Not logged in · Please run /login") {
		t.Errorf("error %q is missing claude's message", err)
	}
	if !errors.Is(err, exitErr) {
		t.Errorf("error %q does not wrap the exit error", err)
	}
}

func TestRunError_RejectedLogin(t *testing.T) {
	exitErr := errors.New("exit status 1")
	for status, want := range map[string]bool{"401": true, "429": false, "null": false} {
		body := `{"is_error":true,"api_error_status":` + status + `,"result":"API Error"}`
		err := runError(exitErr, []byte(body))
		if got := errors.Is(err, summarizer.ErrLoginRejected); got != want {
			t.Errorf("status %s: login rejected = %v, want %v", status, got, want)
		}
		if !errors.Is(err, exitErr) || !strings.Contains(err.Error(), "API Error") {
			t.Errorf("status %s: error = %q", status, err)
		}
	}
}

func TestRunError_UnparseableBodyKeepsExitError(t *testing.T) {
	exitErr := errors.New("exit status 1")

	err := runError(exitErr, []byte("not JSON"))
	if err.Error() != "claudecode: exit status 1" {
		t.Errorf("error = %q, want %q", err, "claudecode: exit status 1")
	}
	if !errors.Is(err, exitErr) {
		t.Errorf("error %q does not wrap the exit error", err)
	}
}
