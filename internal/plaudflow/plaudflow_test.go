package plaudflow

import (
	"audio2note/internal/plaud"
	"context"
	"errors"
	"testing"
	"time"
)

type renameCall struct {
	id      plaud.ID
	newName string
}

// fakePlaud records renames; any other Client method panics on the nil embed.
type fakePlaud struct {
	plaud.Client
	renameCalls []renameCall
	renameErr   error
}

func (r *fakePlaud) RenameFile(_ context.Context, id plaud.ID, newName string) error {
	r.renameCalls = append(r.renameCalls, renameCall{id: id, newName: newName})
	return r.renameErr
}

func defaultNamed(id plaud.ID, name string) plaud.File {
	return plaud.File{ID: id, Filename: name, Extension: ".mp3"}
}

func TestRename_EmptyTitle_NoCalls(t *testing.T) {
	fp := &fakePlaud{}
	Rename(context.Background(), fp, []plaud.File{defaultNamed("a", "2025-03-18 14:30:22")}, "", t.Logf)
	if len(fp.renameCalls) != 0 {
		t.Errorf("rename should not run with empty title; calls = %d", len(fp.renameCalls))
	}
}

func TestRename_SingleFile_DefaultName(t *testing.T) {
	fp := &fakePlaud{}
	Rename(
		context.Background(), fp,
		[]plaud.File{defaultNamed("abc", "2025-03-18 14:30:22")},
		"Quarterly review", t.Logf,
	)
	if len(fp.renameCalls) != 1 {
		t.Fatalf("rename calls = %d, want 1", len(fp.renameCalls))
	}
	if fp.renameCalls[0].id != "abc" || fp.renameCalls[0].newName != "Quarterly review" {
		t.Errorf("rename call = %+v", fp.renameCalls[0])
	}
}

func TestRename_SkipsNonDefaultName(t *testing.T) {
	fp := &fakePlaud{}
	Rename(
		context.Background(), fp,
		[]plaud.File{defaultNamed("abc", "Already named")},
		"Quarterly review", t.Logf,
	)
	if len(fp.renameCalls) != 0 {
		t.Errorf("rename should be skipped when filename isn't default; got %d calls", len(fp.renameCalls))
	}
}

func TestRename_MultiFile_PartSuffixes(t *testing.T) {
	fp := &fakePlaud{}
	Rename(
		context.Background(), fp,
		[]plaud.File{
			defaultNamed("a", "2025-03-18 14:30:22"),
			defaultNamed("b", "2025-03-18 15:00:00"),
			defaultNamed("c", "2025-03-18 15:30:00"),
		},
		"Quarterly review", t.Logf,
	)
	if len(fp.renameCalls) != 3 {
		t.Fatalf("rename calls = %d, want 3", len(fp.renameCalls))
	}
	wants := []string{
		"Quarterly review (part 1/3)",
		"Quarterly review (part 2/3)",
		"Quarterly review (part 3/3)",
	}
	for i, c := range fp.renameCalls {
		if c.newName != wants[i] {
			t.Errorf("call[%d].newName = %q, want %q", i, c.newName, wants[i])
		}
	}
}

func TestRename_MultiFile_MixedDefaultAndManual(t *testing.T) {
	fp := &fakePlaud{}
	Rename(
		context.Background(), fp,
		[]plaud.File{
			defaultNamed("a", "2025-03-18 14:30:22"),
			defaultNamed("b", "User renamed this"),
			defaultNamed("c", "2025-03-18 15:30:00"),
		},
		"Quarterly review", t.Logf,
	)
	if len(fp.renameCalls) != 2 {
		t.Fatalf("rename calls = %d, want 2 (middle one skipped)", len(fp.renameCalls))
	}
	// The skipped file shouldn't shift the suffix numbering — the index in
	// the selection list is what `(part N/M)` reports, so the renamed files
	// keep their original 1/3 and 3/3 markers. This matches the user's
	// mental model of "three recordings, two got renamed."
	if fp.renameCalls[0].newName != "Quarterly review (part 1/3)" {
		t.Errorf("first call newName = %q, want suffix (part 1/3)", fp.renameCalls[0].newName)
	}
	if fp.renameCalls[1].newName != "Quarterly review (part 3/3)" {
		t.Errorf("second call newName = %q, want suffix (part 3/3)", fp.renameCalls[1].newName)
	}
}

func TestRename_APIErrorKeepsGoing(t *testing.T) {
	fp := &fakePlaud{renameErr: errors.New("plaud down")}
	Rename(
		context.Background(), fp,
		[]plaud.File{
			defaultNamed("a", "2025-03-18 14:30:22"),
			defaultNamed("b", "2025-03-18 15:00:00"),
		},
		"Quarterly review", t.Logf,
	)
	// Both rename calls should still fire even though the first errored —
	// best-effort means we don't short-circuit the loop.
	if len(fp.renameCalls) != 2 {
		t.Errorf("rename calls = %d, want 2 even with errors", len(fp.renameCalls))
	}
}

func TestOffsetHighlights(t *testing.T) {
	f := func(d time.Duration) plaud.File { return plaud.File{Duration: d} }
	tests := []struct {
		name     string
		selected []plaud.File
		perFile  [][]time.Duration
		want     []time.Duration
	}{
		{
			name:     "empty",
			selected: nil,
			perFile:  nil,
			want:     nil,
		},
		{
			name:     "single file passes highlights through",
			selected: []plaud.File{f(60 * time.Second)},
			perFile:  [][]time.Duration{{10 * time.Second, 30 * time.Second}},
			want:     []time.Duration{10 * time.Second, 30 * time.Second},
		},
		{
			name:     "two files, second offset by first's duration",
			selected: []plaud.File{f(60 * time.Second), f(40 * time.Second)},
			perFile:  [][]time.Duration{{10 * time.Second}, {5 * time.Second, 20 * time.Second}},
			want:     []time.Duration{10 * time.Second, 65 * time.Second, 80 * time.Second},
		},
		{
			name:     "empty middle file still offsets later files",
			selected: []plaud.File{f(30 * time.Second), f(20 * time.Second), f(10 * time.Second)},
			perFile:  [][]time.Duration{{5 * time.Second}, nil, {1 * time.Second}},
			want:     []time.Duration{5 * time.Second, 51 * time.Second},
		},
		{
			name:     "all empty returns nil",
			selected: []plaud.File{f(60 * time.Second), f(40 * time.Second)},
			perFile:  [][]time.Duration{nil, nil},
			want:     nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := offsetHighlights(tc.selected, tc.perFile)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("got[%d] = %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}
}
