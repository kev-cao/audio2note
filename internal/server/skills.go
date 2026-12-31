package server

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Skills are Claude Code skill folders (each holding a SKILL.md) the user
// mounts at Config.SkillsDir. Before every summary the enabled ones are copied
// to Config.ClaudeSkillsDir, where the claude CLI looks for them. New skills
// start enabled, so only the disabled names are stored.

const (
	disabledSkillsKey = "disabledSkills"
	// managedMarker marks a ClaudeSkillsDir this server created. Without it a
	// non-empty directory is someone's real skills folder and is left alone.
	managedMarker = ".audio2note-managed"
)

type skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

func (s *Server) skills() ([]skill, error) {
	out := []skill{}
	if s.cfg.SkillsDir == "" {
		return out, nil
	}
	entries, err := os.ReadDir(s.cfg.SkillsDir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var disabled []string
	if err := s.store.setting(disabledSkillsKey, &disabled); err != nil {
		return nil, err
	}
	for _, e := range entries {
		desc, ok := skillDescription(filepath.Join(s.cfg.SkillsDir, e.Name(), "SKILL.md"))
		if ok {
			out = append(out, skill{Name: e.Name(), Description: desc, Enabled: !slices.Contains(disabled, e.Name())})
		}
	}
	return out, nil
}

// skillDescription reads the one-line description from a SKILL.md's
// frontmatter. ok is false when the file can't be read.
func skillDescription(path string) (desc string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 0; sc.Scan() && n < 40; n++ {
		if v, found := strings.CutPrefix(sc.Text(), "description:"); found {
			return strings.Trim(strings.TrimSpace(v), `"'>|`), true
		}
	}
	return "", true
}

// installSkills makes ClaudeSkillsDir hold exactly the enabled skills.
func (s *Server) installSkills() error {
	dst := s.cfg.ClaudeSkillsDir
	if dst == "" {
		return nil
	}
	skills, err := s.skills()
	if err != nil {
		return err
	}
	if entries, err := os.ReadDir(dst); err == nil && len(entries) > 0 {
		if _, err := os.Stat(filepath.Join(dst, managedMarker)); err != nil {
			return fmt.Errorf("%s already has files this server didn't put there", dst)
		}
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dst, managedMarker), nil, 0o600); err != nil {
		return err
	}
	for _, sk := range skills {
		if !sk.Enabled {
			continue
		}
		if err := os.CopyFS(filepath.Join(dst, sk.Name), os.DirFS(filepath.Join(s.cfg.SkillsDir, sk.Name))); err != nil {
			return fmt.Errorf("copy skill %s: %w", sk.Name, err)
		}
	}
	return nil
}

func (s *Server) getSkills(w http.ResponseWriter, _ *http.Request) {
	skills, err := s.skills()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": skills})
}

func (s *Server) putSkills(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disabled []string `json:"disabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.saveSetting(disabledSkillsKey, req.Disabled); err != nil {
		fail(w, err)
		return
	}
	s.getSkills(w, r)
}
