package server

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

const promptsKey = "prompts"

// Prompt is a saved set of extra instructions the user can load into a job.
// Jobs store the final text, so editing a prompt never changes past jobs.
type Prompt struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Text string `json:"text"`
}

func (s *Server) getPrompts(w http.ResponseWriter, _ *http.Request) {
	s.changePrompts(w, nil)
}

// putPrompt updates the prompt named in the path, or adds one when there is
// no id in the path.
func (s *Server) putPrompt(w http.ResponseWriter, r *http.Request) {
	var p Prompt
	if !readJSON(w, r, &p) {
		return
	}
	p.ID, p.Name, p.Text = r.PathValue("id"), strings.TrimSpace(p.Name), strings.TrimSpace(p.Text)
	if p.Name == "" || p.Text == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "A saved prompt needs a name and some text.")
		return
	}
	s.changePrompts(w, func(all []Prompt) ([]Prompt, error) {
		for _, o := range all {
			if o.ID != p.ID && strings.EqualFold(o.Name, p.Name) {
				return nil, fmt.Errorf("%w: a saved prompt already has that name", errConflict)
			}
		}
		if p.ID == "" {
			p.ID = rand.Text()
			return append(all, p), nil
		}
		i := slices.IndexFunc(all, func(o Prompt) bool { return o.ID == p.ID })
		if i < 0 {
			return nil, errNotFound
		}
		all[i] = p
		return all, nil
	})
}

func (s *Server) deletePrompt(w http.ResponseWriter, r *http.Request) {
	s.changePrompts(w, func(all []Prompt) ([]Prompt, error) {
		return slices.DeleteFunc(all, func(p Prompt) bool { return p.ID == r.PathValue("id") }), nil
	})
}

// changePrompts applies fn (if any) to the saved list and answers with the
// whole list, sorted by name.
func (s *Server) changePrompts(w http.ResponseWriter, fn func([]Prompt) ([]Prompt, error)) {
	s.promptsMu.Lock()
	defer s.promptsMu.Unlock()
	all := []Prompt{}
	err := s.store.setting(promptsKey, &all)
	if err == nil && fn != nil {
		if all, err = fn(all); err == nil {
			slices.SortFunc(all, func(a, b Prompt) int {
				return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
			})
			err = s.store.saveSetting(promptsKey, all)
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": all})
}
