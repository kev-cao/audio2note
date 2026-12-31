package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"maps"
	"net/http"
	"time"
)

const (
	sessionsKey = "sessions"
	// The __Host- prefix makes browsers insist on Secure and refuse a cookie
	// set by another subdomain.
	sessionCookie = "__Host-audio2note"
	sessionLength = 90 * 24 * time.Hour
	minPassword   = 12
)

// sessionID is what the server stores for a session secret. Keying it with the
// password means the database can't be used to sign in, and changing the
// password signs every device out.
func (s *Server) sessionID(secret string) string {
	m := hmac.New(sha256.New, []byte(s.cfg.Password))
	m.Write([]byte(secret))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return time.Now().Before(s.sessions[s.sessionID(c.Value)])
}

// changeSessions applies fn to a copy, dropping expired sessions, and keeps
// the result only once it is saved.
func (s *Server) changeSessions(fn func(map[string]time.Time)) error {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	next := maps.Clone(s.sessions)
	maps.DeleteFunc(next, func(_ string, expires time.Time) bool { return !time.Now().Before(expires) })
	fn(next)
	if err := s.store.saveSetting(sessionsKey, next); err != nil {
		return err
	}
	s.sessions = next
	return nil
}

func setSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"signedIn": s.signedIn(r)})
}

// postSession signs in. Wrong passwords are answered slowly and one at a time,
// which caps guessing at one try per signInDelay however many are sent.
func (s *Server) postSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !s.signInMu.TryLock() {
		writeError(w, http.StatusTooManyRequests, "busy", "Another sign-in is being checked. Try again in a moment.")
		return
	}
	defer s.signInMu.Unlock()
	got, want := sha256.Sum256([]byte(req.Password)), sha256.Sum256([]byte(s.cfg.Password))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		time.Sleep(s.signInDelay)
		writeError(w, http.StatusForbidden, "wrong_password", "That password isn’t right.")
		return
	}
	secret := rand.Text()
	if err := s.changeSessions(func(m map[string]time.Time) {
		m[s.sessionID(secret)] = time.Now().Add(sessionLength)
	}); err != nil {
		fail(w, err)
		return
	}
	setSessionCookie(w, secret, int(sessionLength.Seconds()))
	writeJSON(w, http.StatusOK, map[string]bool{"signedIn": true})
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := s.changeSessions(func(m map[string]time.Time) { delete(m, s.sessionID(c.Value)) }); err != nil {
			fail(w, err)
			return
		}
	}
	setSessionCookie(w, "", -1)
	writeJSON(w, http.StatusOK, map[string]bool{"signedIn": false})
}
