package server

import (
	"audio2note/internal/config"
	"audio2note/internal/summarizer"
	"audio2note/internal/transcriber"
	"net/http"
	"slices"
	"strings"
)

const (
	claudeModelKey = "claudeModel"
	deleteAudioKey = "deleteAudio"
)

// claudeModels are Claude Code's names for the newest model of each kind.
// "" leaves the choice to Claude Code.
var claudeModels = []string{"", "sonnet", "opus", "haiku"}

// claudeModel is the model for new summaries. It is kept out of the shared
// config file because it only applies to the web app.
func (s *Server) claudeModel() (string, error) {
	var m string
	err := s.store.setting(claudeModelKey, &m)
	return m, err
}

// deleteAudio is whether new jobs start with Options.DeleteAudio ticked.
func (s *Server) deleteAudio() (bool, error) {
	var on bool
	err := s.store.setting(deleteAudioKey, &on)
	return on, err
}

// configView is what the web app sees. It has no field for the Plaud token on
// purpose: the token can be replaced but never read back.
type configView struct {
	DefaultTranscriber string   `json:"defaultTranscriber"`
	DefaultSummarizer  string   `json:"defaultSummarizer"`
	BasePrompt         string   `json:"basePrompt"`
	ObsidianVault      string   `json:"obsidianVault"`
	PlaudTokenSet      bool     `json:"plaudTokenSet"`
	ClaudeModel        string   `json:"claudeModel"`
	DeleteAudio        bool     `json:"deleteAudio"`
	Transcribers       []string `json:"transcribers"`
	Summarizers        []string `json:"summarizers"`
}

func (s *Server) getConfig(w http.ResponseWriter, _ *http.Request) {
	cfg, err := config.Effective()
	if err != nil {
		fail(w, err)
		return
	}
	model, err := s.claudeModel()
	if err != nil {
		fail(w, err)
		return
	}
	deleteAudio, err := s.deleteAudio()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, configView{
		ClaudeModel: model, DeleteAudio: deleteAudio,
		DefaultTranscriber: cfg.DefaultTranscriber, DefaultSummarizer: cfg.DefaultSummarizer,
		BasePrompt: cfg.BasePrompt, ObsidianVault: cfg.ObsidianVault, PlaudTokenSet: cfg.PlaudToken != "",
		Transcribers: transcriber.Names(), Summarizers: summarizer.Names(),
	})
}

// patchConfig changes only the keys present in the request. A blank basePrompt
// goes back to the default.
func (s *Server) patchConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DefaultTranscriber *string `json:"defaultTranscriber"`
		DefaultSummarizer  *string `json:"defaultSummarizer"`
		BasePrompt         *string `json:"basePrompt"`
		ObsidianVault      *string `json:"obsidianVault"`
		PlaudToken         *string `json:"plaudToken"`
		ClaudeModel        *string `json:"claudeModel"`
		DeleteAudio        *bool   `json:"deleteAudio"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "invalid_setting", msg) }
	if v := req.DefaultTranscriber; v != nil && !slices.Contains(transcriber.Names(), *v) {
		bad("Unknown transcriber.")
		return
	}
	if v := req.DefaultSummarizer; v != nil && !slices.Contains(summarizer.Names(), *v) {
		bad("Unknown summarizer.")
		return
	}
	if v := req.ClaudeModel; v != nil && !slices.Contains(claudeModels, *v) {
		bad("Unknown Claude model.")
		return
	}
	if v := req.ObsidianVault; v != nil {
		*v = strings.TrimSpace(*v)
		if err := checkVault(*v); err != nil {
			bad(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
			return
		}
	}
	if v := req.PlaudToken; v != nil {
		*v = strings.TrimSpace(*v)
		if *v == "" {
			bad("Enter a Plaud token.")
			return
		}
		if err := s.cfg.CheckToken(r.Context(), *v); err != nil {
			if rejected(err) {
				bad("Plaud didn't accept that token. The old one is still saved.")
			} else {
				writeError(w, http.StatusBadGateway, "plaud_unavailable", "Couldn't reach Plaud to check that token, so it wasn't saved.")
			}
			return
		}
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	cfg, err := config.Load() // raw file, so defaults aren't written out
	if err != nil {
		fail(w, err)
		return
	}
	for _, f := range []struct{ dst, v *string }{
		{&cfg.DefaultTranscriber, req.DefaultTranscriber}, {&cfg.DefaultSummarizer, req.DefaultSummarizer},
		{&cfg.BasePrompt, req.BasePrompt}, {&cfg.ObsidianVault, req.ObsidianVault}, {&cfg.PlaudToken, req.PlaudToken},
	} {
		if f.v != nil {
			*f.dst = strings.TrimSpace(*f.v)
		}
	}
	if err := config.Save(cfg); err != nil {
		fail(w, err)
		return
	}
	if req.ClaudeModel != nil {
		if err := s.store.saveSetting(claudeModelKey, *req.ClaudeModel); err != nil {
			fail(w, err)
			return
		}
	}
	if req.DeleteAudio != nil {
		if err := s.store.saveSetting(deleteAudioKey, *req.DeleteAudio); err != nil {
			fail(w, err)
			return
		}
	}
	if req.PlaudToken != nil {
		s.forgetLibrary()
	}
	s.getConfig(w, r)
}
