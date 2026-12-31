package cmd

import (
	"audio2note/internal/plaud"
	"audio2note/internal/runner"
	"audio2note/internal/server"
	"audio2note/internal/summarizer"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"

	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	var listen, dataDir, runnerURL, skillsDir, claudeSkillsDir string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the API server behind the web app",
		Long: "Runs the job queue and HTTP API that the web app uses. Set AUDIO2NOTE_API_TOKEN to the " +
			"secret the web app's proxy sends, and AUDIO2NOTE_PASSWORD to the password you sign in with. Transcription is done by `audio2note runner`.",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sum, err := summarizer.Get("claudecode")
			if err != nil {
				return err
			}
			token := os.Getenv("AUDIO2NOTE_API_TOKEN")
			password := os.Getenv("AUDIO2NOTE_PASSWORD")
			// Child processes (the summarizer) have no use for them.
			os.Unsetenv("AUDIO2NOTE_API_TOKEN")
			os.Unsetenv("AUDIO2NOTE_PASSWORD")
			run := runner.Client{BaseURL: runnerURL}
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			srv, err := server.New(ctx, server.Config{
				Token: token, Password: password, DataDir: dataDir, SkillsDir: skillsDir, ClaudeSkillsDir: claudeSkillsDir, Transcriber: run, Summarizer: sum,
				ClaudeToken: os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"),
				NewPlaud:    plaud.NewClient,
				CheckToken: func(ctx context.Context, token string) error {
					return plaud.NewClientWithToken(token).Validate(ctx)
				},
				CheckRunner: run.Check,
				CheckClaude: func() error {
					if _, err := exec.LookPath("claude"); err != nil {
						return errors.New("the claude command isn't installed")
					}
					// macOS keeps the login in the Keychain; Linux needs it in the environment.
					if runtime.GOOS == "linux" && os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") == "" && os.Getenv("ANTHROPIC_API_KEY") == "" {
						return errors.New("CLAUDE_CODE_OAUTH_TOKEN isn't set; run `claude setup-token` and add it to .env")
					}
					return nil
				},
			})
			if err != nil {
				return err
			}
			return listenAndServe(cmd.Context(), listen, srv.Handler())
		},
	}
	cmd.Flags().StringVar(&listen, "listen", ":8484", "Address to listen on")
	cmd.Flags().StringVar(&dataDir, "data-dir", "/data", "Directory for job history and transcripts")
	cmd.Flags().StringVar(&runnerURL, "runner-url", "http://host.docker.internal:8485", "Where `audio2note runner` is listening")
	cmd.Flags().StringVar(&skillsDir, "skills-dir", "", "Folder of Claude skills to offer the summarizer")
	cmd.Flags().StringVar(&claudeSkillsDir, "claude-skills-dir", "", "Where claude reads skills from; the server manages this folder, so only set it in a container")
	return cmd
}
