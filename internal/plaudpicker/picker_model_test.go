package plaudpicker

import (
	"audio2note/internal/plaud"
	"context"
	"errors"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// fakePager serves pages keyed by the cursor requested and records call counts.
type fakePager struct {
	pages          map[string]pageState
	all            []plaud.File
	listPageCalls  int
	listFilesCalls int
}

func (f *fakePager) ListPageBasic(context.Context, string) ([]plaud.File, string, error) {
	return nil, "", nil
}
func (f *fakePager) WithDetails(_ context.Context, files []plaud.File) ([]plaud.File, error) {
	return files, nil
}

func (f *fakePager) ListPage(_ context.Context, cursor string) ([]plaud.File, string, error) {
	f.listPageCalls++
	p := f.pages[cursor]
	return p.files, p.nextCursor, nil
}
func (f *fakePager) ListFiles(context.Context) ([]plaud.File, error) {
	f.listFilesCalls++
	return f.all, nil
}
func (f *fakePager) Validate(context.Context) error { return nil }
func (f *fakePager) DownloadRecording(context.Context, plaud.ID, string) (string, error) {
	return "", nil
}
func (f *fakePager) DownloadTranscript(context.Context, plaud.ID, string) (string, error) {
	return "", nil
}
func (f *fakePager) GetHighlights(context.Context, plaud.ID) ([]plaud.Highlight, error) {
	return nil, nil
}
func (f *fakePager) RenameFile(context.Context, plaud.ID, string) error { return nil }
func (f *fakePager) TrashFiles(context.Context, []plaud.ID) error       { return nil }

func (f *fakePager) ListTrash(context.Context) ([]plaud.TrashItem, error)        { return nil, nil }
func (f *fakePager) RestoreTrash(context.Context, plaud.TrashItem) error         { return nil }
func (f *fakePager) DeleteTrash(context.Context, plaud.TrashItem) error          { return nil }
func (f *fakePager) DeleteFiles(context.Context, []plaud.ID) ([]plaud.ID, error) { return nil, nil }

func newTestModel(client plaud.Client) model {
	return model{ctx: context.Background(), client: client, list: newList(), seen: map[plaud.ID]plaud.File{}, loading: true}
}

// drive runs one Update and, if it returns a command, runs that command and
// feeds the resulting message back once. This collapses the async fetch round
// trip (cmd → msg → Update) the runtime would otherwise perform.
func drive(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	next, cmd := m.Update(msg)
	m = next.(model)
	if cmd == nil {
		return m
	}
	out := cmd()
	if out == nil {
		return m
	}
	// tea.Quit returns a QuitMsg we don't feed back; only data messages matter.
	switch out.(type) {
	case pageLoadedMsg, allLoadedMsg, errMsg:
		next, _ = m.Update(out)
		m = next.(model)
	}
	return m
}

func keyMsg(s string) tea.KeyMsg {
	switch s {
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "left":
		return tea.KeyMsg{Type: tea.KeyLeft}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
	}
}

func file(id string) plaud.File { return plaud.File{ID: plaud.ID(id), Filename: id} }

func twoPageClient() *fakePager {
	return &fakePager{
		pages: map[string]pageState{
			"":   {nextCursor: "c1", files: []plaud.File{file("of_a"), file("of_b")}},
			"c1": {nextCursor: "", files: []plaud.File{file("of_c")}},
		},
		all: []plaud.File{file("of_a"), file("of_b"), file("of_c")},
	}
}

func TestPicker_PagesForwardAndBackLazily(t *testing.T) {
	c := twoPageClient()
	m := newTestModel(c)
	m = drive(t, m, m.Init()())

	if m.pageIdx != 0 || len(m.list.Items()) != 2 {
		t.Fatalf("after first page: pageIdx=%d items=%d", m.pageIdx, len(m.list.Items()))
	}
	if c.listPageCalls != 1 {
		t.Fatalf("listPageCalls = %d, want 1 (only first page fetched)", c.listPageCalls)
	}

	// Right from the last loaded page fetches the next page.
	m = drive(t, m, keyMsg("right"))
	if m.pageIdx != 1 || len(m.list.Items()) != 1 {
		t.Fatalf("after right: pageIdx=%d items=%d", m.pageIdx, len(m.list.Items()))
	}
	if c.listPageCalls != 2 {
		t.Fatalf("listPageCalls = %d, want 2", c.listPageCalls)
	}

	// Left returns to the cached first page with no new fetch.
	m = drive(t, m, keyMsg("left"))
	if m.pageIdx != 0 || len(m.list.Items()) != 2 {
		t.Fatalf("after left: pageIdx=%d items=%d", m.pageIdx, len(m.list.Items()))
	}
	// Right again is served from cache (still 2 fetches total).
	m = drive(t, m, keyMsg("right"))
	if m.pageIdx != 1 || c.listPageCalls != 2 {
		t.Fatalf("after cached right: pageIdx=%d calls=%d", m.pageIdx, c.listPageCalls)
	}
}

func TestPicker_SelectionPersistsAcrossPages(t *testing.T) {
	c := twoPageClient()
	m := newTestModel(c)
	m = drive(t, m, m.Init()())

	// Pick the first item on page 0.
	m = drive(t, m, keyMsg(" "))
	if len(m.pickedIDs) != 1 || m.pickedIDs[0] != "of_a" {
		t.Fatalf("after space: pickedIDs=%v", m.pickedIDs)
	}

	// Move to page 1, pick there too; page-0 pick must survive.
	m = drive(t, m, keyMsg("right"))
	m = drive(t, m, keyMsg(" "))
	if len(m.pickedIDs) != 2 || m.pickedIDs[1] != "of_c" {
		t.Fatalf("after second pick: pickedIDs=%v", m.pickedIDs)
	}

	// Confirm resolves both IDs back to files via seen.
	m = drive(t, m, keyMsg("enter"))
	if !m.confirmed {
		t.Fatal("expected confirmed")
	}
	if _, ok := m.seen["of_a"]; !ok {
		t.Error("of_a missing from seen")
	}
	if _, ok := m.seen["of_c"]; !ok {
		t.Error("of_c missing from seen")
	}
}

func TestPicker_SearchLoadsWholeLibrary(t *testing.T) {
	c := twoPageClient()
	m := newTestModel(c)
	m = drive(t, m, m.Init()())

	// "/" before everything is loaded triggers a full load.
	m = drive(t, m, keyMsg("/"))
	if !m.allLoaded {
		t.Fatal("expected allLoaded after '/'")
	}
	if c.listFilesCalls != 1 {
		t.Fatalf("listFilesCalls = %d, want 1", c.listFilesCalls)
	}
	if len(m.list.Items()) != 3 {
		t.Fatalf("after load-all: items=%d, want 3", len(m.list.Items()))
	}
}

func TestPicker_EmptyLibraryErrors(t *testing.T) {
	c := &fakePager{pages: map[string]pageState{"": {nextCursor: "", files: nil}}}
	m := newTestModel(c)
	m = drive(t, m, m.Init()())
	if !errors.Is(m.err, errEmptyLibrary) {
		t.Fatalf("err = %v, want errEmptyLibrary", m.err)
	}
}
