package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, registered as "sqlite"
)

// State is where a job is in its lifecycle.
type State string

const (
	Queued           State = "queued"
	Downloading      State = "downloading"
	Transcribing     State = "transcribing"
	AwaitingSpeakers State = "awaiting_speakers"
	Summarizing      State = "summarizing"
	Done             State = "done"
	Failed           State = "failed"
	Cancelled        State = "cancelled"
)

func (s State) running() bool {
	return s == Downloading || s == Transcribing || s == Summarizing
}

func (s State) finished() bool { return s == Done || s == Failed || s == Cancelled }

// Recording is the part of a Plaud recording the server remembers.
type Recording struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	DurationMS int64     `json:"durationMs"`
	RecordedAt time.Time `json:"recordedAt"`
}

// Options are the per-job choices made in the web app.
type Options struct {
	ReviewSpeakers bool `json:"reviewSpeakers"`
	RenameInPlaud  bool `json:"renameInPlaud"`
	// DeleteAudio permanently deletes the recordings from Plaud once they are
	// transcribed.
	DeleteAudio bool   `json:"deleteAudio"`
	ExtraPrompt string `json:"extraPrompt"`
}

// Stage records when a job entered and left one of its running states.
type Stage struct {
	Name       State      `json:"name"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// Job is one request to turn recordings into a note. It is stored and sent to
// the web app in this shape.
type Job struct {
	ID string `json:"id"`
	// Rev goes up with every change, so a client can ignore updates that
	// arrive out of order.
	Rev        int         `json:"rev"`
	Recordings []Recording `json:"recordings"`
	Options    Options     `json:"options"`
	State      State       `json:"state"`
	Stages     []Stage     `json:"stages"`
	// HasTranscript means the transcript is saved, so a retry skips straight
	// to summarizing.
	HasTranscript bool `json:"hasTranscript"`
	// SpeakersReviewed is set once the user has named (or skipped) speakers.
	SpeakersReviewed bool            `json:"speakersReviewed"`
	Highlights       []time.Duration `json:"highlights,omitempty"`
	Title            string          `json:"title"`
	NotePath         string          `json:"notePath"` // relative to the vault
	VaultName        string          `json:"vaultName"`
	// Erased lists the recordings the user deleted from the web app for good.
	// The job goes with the last of them.
	Erased []string `json:"erased,omitempty"`
	// AudioDeleted lists the recordings that were permanently deleted from
	// Plaud but stay in the web app, with this job.
	AudioDeleted []string `json:"audioDeleted,omitempty"`
	// AudioError says why audio that should have been deleted is still there.
	AudioError string     `json:"audioError,omitempty"`
	Error      string     `json:"error"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type store struct{ db *sql.DB }

func openStore(path string) (*store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; avoids SQLITE_BUSY
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS jobs (id TEXT PRIMARY KEY, created_ms INTEGER NOT NULL, data TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS recordings (id TEXT PRIMARY KEY, data TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, data TEXT NOT NULL);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &store{db}, nil
}

func (s *store) saveJob(j Job) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO jobs (id, created_ms, data) VALUES (?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, j.ID, j.CreatedAt.UnixMilli(), string(b))
	return err
}

// setting loads a stored value into v, leaving v alone when there is none.
func (s *store) setting(key string, v any) error {
	var data string
	err := s.db.QueryRow(`SELECT data FROM settings WHERE key = ?`, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(data), v)
}

func (s *store) saveSetting(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings (key, data) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET data = excluded.data`, key, string(b))
	return err
}

// jobs returns every job, oldest first.
func (s *store) jobs() ([]Job, error) {
	rows, err := s.db.Query(`SELECT data FROM jobs ORDER BY created_ms, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var data string
		var j Job
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &j); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// saveRecordings remembers what Plaud listed, so a job can be created from IDs
// alone without trusting anything else the browser sends.
func (s *store) saveRecordings(recs []Recording) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO recordings (id, data) VALUES (?, ?)
			ON CONFLICT (id) DO UPDATE SET data = excluded.data`, r.ID, string(b)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *store) deleteJob(id string) error {
	_, err := s.db.Exec(`DELETE FROM jobs WHERE id = ?`, id)
	return err
}

func (s *store) forgetRecordings(ids []string) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`DELETE FROM recordings WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) recording(id string) (Recording, bool, error) {
	var data string
	var r Recording
	err := s.db.QueryRow(`SELECT data FROM recordings WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	return r, true, json.Unmarshal([]byte(data), &r)
}
