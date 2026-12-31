package server

import (
	"audio2note/internal/summarizer"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"time"
)

const (
	claudeTokenKey = "claudeToken"
	// Tokens from `claude setup-token` last a year.
	claudeTokenLife = 365 * 24 * time.Hour
	claudeTokenWarn = 30 * 24 * time.Hour
)

// claudeToken is what the server remembers about the Claude token it runs
// with. The token carries no dates, so its age counts from when the server
// first saw it, which is late if the token was created well before that.
type claudeToken struct {
	ID       string    `json:"id"` // a hash; the token itself is never stored
	AddedAt  time.Time `json:"addedAt"`
	Rejected bool      `json:"rejected"`
}

func (t claudeToken) expiring() bool {
	return time.Since(t.AddedAt) > claudeTokenLife-claudeTokenWarn
}

// trackClaudeToken starts a fresh record when the token has been replaced.
func (s *Server) trackClaudeToken() error {
	sum := sha256.Sum256([]byte(s.cfg.ClaudeToken))
	id := hex.EncodeToString(sum[:])
	var t claudeToken
	if err := s.store.setting(claudeTokenKey, &t); err != nil || t.ID == id {
		return err
	}
	return s.store.saveSetting(claudeTokenKey, claudeToken{ID: id, AddedAt: time.Now()})
}

func (s *Server) claudeToken() claudeToken {
	var t claudeToken
	if err := s.store.setting(claudeTokenKey, &t); err != nil {
		log.Printf("read claude token record: %v", err)
	}
	return t
}

// noteClaudeLogin remembers whether Claude accepted its login in a run that
// ended with err. Only a real run can tell: `claude auth status` doesn't check
// the token. Other failures say nothing about the login, so they change
// nothing.
func (s *Server) noteClaudeLogin(err error) {
	rejected := errors.Is(err, summarizer.ErrLoginRejected)
	if err != nil && !rejected {
		return
	}
	t := s.claudeToken()
	t.Rejected = rejected
	if err := s.store.saveSetting(claudeTokenKey, t); err != nil {
		log.Printf("save claude token record: %v", err)
	}
}
