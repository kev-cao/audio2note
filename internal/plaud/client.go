package plaud

import (
	"context"
	"time"
)

// ID is a Plaud recording's file identifier (the "of_"-prefixed string the API
// assigns). It keys the file-detail endpoint, which in turn yields the node ID,
// version, and content URLs needed for every other operation.
type ID string

// File is a recording listed in a user's Plaud library.
type File struct {
	ID            ID
	Filename      string
	Extension     string // ".mp3", ".ogg", etc. — derived from the storage name
	Duration      time.Duration
	HasTranscript bool
	CreatedAt     time.Time // when the recording was made; zero if Plaud didn't say
}

// Highlight is a user-marked moment in a recording, expressed as an offset
// from the start.
type Highlight time.Duration

// Client is the abstraction over the Plaud API used elsewhere in audio2note.
// Implementations may hit the real service or be mocked for tests.
type Client interface {
	// Validate confirms the configured bearer token is still accepted by
	// Plaud. Returns nil on success.
	Validate(ctx context.Context) error

	// ListFiles returns every recording in the authenticated user's library,
	// walking all pages. Used when the whole library is needed at once (e.g.
	// searching across it).
	ListFiles(ctx context.Context) ([]File, error)

	// ListPage returns one page of recordings starting at cursor ("" for the
	// first page) and the cursor for the next page ("" when there are no more).
	ListPage(ctx context.Context, cursor string) (files []File, nextCursor string, err error)

	// ListPageBasic is ListPage without the per-recording detail requests:
	// Extension and HasTranscript are left empty. One request per page.
	ListPageBasic(ctx context.Context, cursor string) (files []File, nextCursor string, err error)

	// WithDetails returns files with Extension and HasTranscript filled in.
	WithDetails(ctx context.Context, files []File) ([]File, error)

	// DownloadRecording downloads the audio for the given recording to
	// outputFilePath and returns the absolute path on disk.
	DownloadRecording(ctx context.Context, id ID, outputFilePath string) (string, error)

	// DownloadTranscript downloads the speaker-attributed transcript for the
	// recording to outputFilePath and returns the absolute path on disk. The
	// file is written as plain JSON (Plaud stores it gzipped; the
	// decompression happens during download).
	DownloadTranscript(ctx context.Context, id ID, outputFilePath string) (string, error)

	// GetHighlights returns the user-marked highlight timestamps for the
	// recording.
	GetHighlights(ctx context.Context, id ID) ([]Highlight, error)

	// RenameFile updates the filename ("title") of the recording on Plaud.
	// Used by `audio2note plaud run` after summarization to replace the
	// default `YYYY-MM-DD HH:MM:SS` timestamp with a meaningful title.
	RenameFile(ctx context.Context, id ID, newName string) error

	// TrashFiles moves recordings to Plaud's trash, where they can still be
	// restored. Recordings Plaud no longer has are skipped.
	TrashFiles(ctx context.Context, ids []ID) error

	// DeleteFiles permanently deletes recordings, wherever they are. This can't
	// be undone. It returns the ones that are gone, even when others failed.
	// Recordings Plaud no longer has count as gone.
	DeleteFiles(ctx context.Context, ids []ID) ([]ID, error)

	// ListTrash returns everything in Plaud's trash, latest first.
	ListTrash(ctx context.Context) ([]TrashItem, error)

	// RestoreTrash puts an item from ListTrash back where it was.
	RestoreTrash(ctx context.Context, item TrashItem) error

	// DeleteTrash permanently deletes an item from ListTrash and every
	// recording in it. This can't be undone.
	DeleteTrash(ctx context.Context, item TrashItem) error
}

// TrashItem is one entry in Plaud's trash. Plaud keeps each recording in a
// folder of its own, so an entry is usually a folder holding one recording,
// but a folder the user made can hold many.
type TrashItem struct {
	NodeID    string
	Version   int64
	Name      string
	TrashedAt time.Time
	Files     []File // every recording inside, at any depth; no Extension or HasTranscript
}
