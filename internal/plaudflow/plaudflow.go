// Package plaudflow holds the steps around the pipeline for Plaud recordings:
// downloading (and stitching) audio, collecting highlights, and renaming the
// recording afterward. The CLI and the API server share it.
package plaudflow

import (
	"audio2note/internal/audiostitch"
	"audio2note/internal/plaud"
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"time"
)

// defaultNameRegex matches Plaud's default `YYYY-MM-DD HH:MM:SS`
// filenames. When the file's name doesn't match, the user already renamed it
// and we leave it alone (see Rename).
var defaultNameRegex = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)

// IsDefaultName reports whether name is Plaud's default timestamp name, i.e.
// the user hasn't named the recording.
func IsDefaultName(name string) bool { return defaultNameRegex.MatchString(name) }

// Logf receives one progress or warning line (no trailing newline).
type Logf func(format string, args ...any)

// Rename updates the filename on each selected Plaud recording to a
// summarizer-produced title. Best-effort: an empty title, a file that's
// already been manually renamed, or a per-file API error each surface as a
// warning line — they never abort the command. Multi-file selections get
// `(part N/M)` suffixes so the stitched recording is still discoverable as a
// group.
func Rename(
	ctx context.Context, client plaud.Client, selected []plaud.File, title string, logf Logf,
) {
	if title == "" {
		logf("→ summarizer did not produce a title, skipping Plaud rename")
		return
	}
	for i, f := range selected {
		if !defaultNameRegex.MatchString(f.Filename) {
			logf("→ Plaud file %q already renamed, skipping", f.Filename)
			continue
		}
		newName := title
		if len(selected) > 1 {
			newName = fmt.Sprintf("%s (part %d/%d)", title, i+1, len(selected))
		}
		if err := client.RenameFile(ctx, f.ID, newName); err != nil {
			logf("→ couldn't rename Plaud file %s: %v", f.Filename, err)
			continue
		}
		logf("→ renamed Plaud file %s → %q", f.Filename, newName)
	}
}

// Download downloads every selected recording into workDir and,
// if there's more than one, stitches them into a single mp3/ogg via ffmpeg.
// Returns the absolute path of the file the transcriber should consume.
func Download(
	ctx context.Context, client plaud.Client, selected []plaud.File, workDir string, logf Logf,
) (string, error) {
	if len(selected) == 1 {
		only := selected[0]
		tmpPath := filepath.Join(workDir, "plaud-"+string(only.ID)+only.Extension)
		logf("→ downloading recording for %s → %s", only.Filename, tmpPath)
		path, err := client.DownloadRecording(ctx, only.ID, tmpPath)
		if err != nil {
			return "", fmt.Errorf("download recording: %w", err)
		}
		return path, nil
	}

	ext := selected[0].Extension
	for _, f := range selected[1:] {
		if f.Extension != ext {
			return "", fmt.Errorf("cannot stitch recordings with mismatched formats: %s (%s) and %s (%s)", selected[0].Filename, ext, f.Filename, f.Extension)
		}
	}

	paths := make([]string, len(selected))
	for i, f := range selected {
		tmpPath := filepath.Join(workDir, "plaud-"+string(f.ID)+f.Extension)
		logf("→ downloading recording %d/%d: %s → %s", i+1, len(selected), f.Filename, tmpPath)
		p, err := client.DownloadRecording(ctx, f.ID, tmpPath)
		if err != nil {
			return "", fmt.Errorf("download recording %s: %w", f.Filename, err)
		}
		paths[i] = p
	}

	stitched := filepath.Join(workDir, "stitched"+ext)
	logf("→ stitching %d recordings → %s", len(paths), stitched)
	if err := audiostitch.Stitch(ctx, paths, stitched); err != nil {
		return "", err
	}
	return stitched, nil
}

// Highlights pulls highlights for every selected recording in
// order and merges them into a single timeline, adding the cumulative
// duration of earlier recordings to each highlight so the offsets line up
// with the stitched audio.
func Highlights(
	ctx context.Context, client plaud.Client, selected []plaud.File, logf Logf,
) ([]time.Duration, error) {
	perFile := make([][]time.Duration, len(selected))
	for i, f := range selected {
		hl, err := fileHighlights(ctx, client, f, logf)
		if err != nil {
			return nil, err
		}
		perFile[i] = hl
	}
	return offsetHighlights(selected, perFile), nil
}

// offsetHighlights merges per-file highlight slices into one timeline by
// adding the cumulative duration of earlier files. Pure function — easy to
// test independently of the Plaud client.
func offsetHighlights(selected []plaud.File, perFile [][]time.Duration) []time.Duration {
	if len(selected) == 0 {
		return nil
	}
	var total int
	for _, hl := range perFile {
		total += len(hl)
	}
	if total == 0 {
		return nil
	}
	out := make([]time.Duration, 0, total)
	var offset time.Duration
	for i, f := range selected {
		for _, h := range perFile[i] {
			out = append(out, offset+h)
		}
		offset += f.Duration
	}
	return out
}

// fileHighlights gets the user-marked highlight timestamps for one
// recording. Failures are non-fatal: a warning is printed and the caller
// proceeds without highlights for that recording.
func fileHighlights(
	ctx context.Context, client plaud.Client, f plaud.File, logf Logf,
) ([]time.Duration, error) {
	hl, err := client.GetHighlights(ctx, f.ID)
	if err != nil {
		logf("→ couldn't fetch highlights for %s: %v (proceeding without)", f.Filename, err)
		return nil, nil
	}
	if len(hl) == 0 {
		return nil, nil
	}
	logf("→ got %d highlight(s) for %s", len(hl), f.Filename)
	out := make([]time.Duration, len(hl))
	for i, h := range hl {
		out[i] = time.Duration(h)
	}
	return out, nil
}
