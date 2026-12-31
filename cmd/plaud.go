package cmd

import (
	"audio2note/internal/config"
	"audio2note/internal/pipeline"
	"audio2note/internal/plaud"
	"audio2note/internal/plaudflow"
	"audio2note/internal/plaudpicker"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

const plaudSetupInstructions = `To get your Plaud bearer token:
  1. Open https://web.plaud.ai in your browser and sign in.
  2. Open the browser dev tools and go to the site's local storage.
  3. Find the key "pld_session.tokens" and copy the value of its "token" field.

`

// logStdout prints one plaudflow progress line.
func logStdout(format string, args ...any) { fmt.Printf(format+"\n", args...) }

func newPlaudCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plaud",
		Short: "Plaud-related commands",
	}
	cmd.AddCommand(newPlaudAuthCmd(), newPlaudRunCmd())
	return cmd
}

func newPlaudRunCmd() *cobra.Command {
	var f flags
	cmd := &cobra.Command{
		Use:           "run",
		Short:         "Pick a Plaud recording and run the transcribe + summarize pipeline",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Fast-fail before any Plaud work if --denoise/--enhance-audio's tools are missing.
			if err := validateAudioProcessing(f); err != nil {
				return err
			}
			cfg, err := config.Effective()
			if err != nil {
				return err
			}
			if err := applyConfig(cmd, &f, cfg); err != nil {
				return err
			}
			client, err := plaud.NewClient()
			if err != nil {
				if errors.Is(err, plaud.ErrMissing) {
					return errors.New("missing bearer token, please run `audio2note plaud auth setup`")
				}
				return err
			}
			return runPlaud(cmd.Context(), client, f, cfg, cmd.Flags().Changed("obsidian-vault"))
		},
	}
	addPipelineFlags(cmd, &f)
	// --no-rename is Plaud-specific so it lives on this subcommand only
	// (not in addPipelineFlags, which is shared with the local-file root).
	cmd.Flags().BoolVar(&f.noRename, "no-rename", false, "Disable auto-renaming the Plaud recording to a summarizer-produced title after a successful run")
	return cmd
}

// runPlaud is the testable post-construction handler: lists, opens the
// picker, and (on a successful pick) hands off to runPlaudAfterPick. The
// picker itself isn't covered by tests (TUI); runPlaudAfterPick is.
func runPlaud(
	ctx context.Context, client plaud.Client, f flags, cfg config.Config, vaultFlagSet bool,
) error {
	selected, ok, err := plaudpicker.Pick(ctx, client)
	if err != nil {
		return fmt.Errorf("plaud picker: %w", err)
	}
	if !ok || len(selected) == 0 {
		return errors.New("plaud selection cancelled")
	}
	workDir, err := newWorkDir(f)
	if err != nil {
		return err
	}
	opts, err := runPlaudAfterPick(ctx, client, selected, f, cfg, vaultFlagSet, workDir)
	if err != nil {
		return err
	}
	result, err := pipeline.Run(ctx, opts)
	if err != nil {
		return err
	}
	if !f.noRename && !f.transcribeOnly {
		plaudflow.Rename(ctx, client, selected, result.Title, logStdout)
	}
	return nil
}

// runPlaudAfterPick downloads what's needed based on the flag combination,
// fetches highlights for every selected recording (offsetting timestamps so
// they line up with the stitched timeline), and returns the fully populated
// pipeline.Options. The caller invokes pipeline.Run — separating the
// side-effecting Plaud work from the pipeline invocation makes this function
// testable in isolation.
func runPlaudAfterPick(
	ctx context.Context,
	client plaud.Client,
	selected []plaud.File,
	f flags,
	cfg config.Config,
	vaultFlagSet bool,
	workDir string,
) (pipeline.Options, error) {
	if len(selected) == 0 {
		return pipeline.Options{}, errors.New("no recordings selected")
	}
	transcriptPath, err := resolveTranscriptPath(f, workDir)
	if err != nil {
		return pipeline.Options{}, err
	}

	var audioPath string
	if f.summarizeOnly {
		if err := resolveSummarizeOnlyTranscript(ctx, client, selected, transcriptPath); err != nil {
			return pipeline.Options{}, err
		}
	} else {
		path, err := plaudflow.Download(ctx, client, selected, workDir, logStdout)
		if err != nil {
			return pipeline.Options{}, err
		}
		audioPath = path
	}

	highlights, err := plaudflow.Highlights(ctx, client, selected, logStdout)
	if err != nil {
		return pipeline.Options{}, err
	}

	opts, err := buildOptions(f, cfg, audioPath, transcriptPath, vaultFlagSet)
	if err != nil {
		return pipeline.Options{}, err
	}
	opts.Highlights = highlights
	opts.WorkDir = workDir
	// Only ask the summarizer for a title when we're actually going to
	// use it for rename; otherwise we'd spend tokens and add a flag-handshake
	// step for no reason.
	opts.RequestTitle = !f.noRename && !f.transcribeOnly
	return opts, nil
}

// resolveSummarizeOnlyTranscript prepares the transcript file for
// --summarize-only mode. With a single recording, falls back to downloading
// from Plaud when no local file exists (preserving the long-standing
// transcribe-only → manual MW export → summarize-only workflow described in
// the TODO below). With multiple recordings, requires the local transcript to
// already exist — we don't stitch JSON transcripts.
func resolveSummarizeOnlyTranscript(
	ctx context.Context, client plaud.Client, selected []plaud.File, transcriptPath string,
) error {
	if len(selected) > 1 {
		if _, err := os.Stat(transcriptPath); err != nil {
			return fmt.Errorf("--summarize-only with multiple recordings requires --transcript-file to point at an existing transcript (typically one you produced earlier with --transcribe-only on the same selection); %w", err)
		}
		fmt.Printf("→ using existing transcript file %s; fetching highlights from %d recordings\n", transcriptPath, len(selected))
		return nil
	}
	// TODO(plaud-mw-export): once the MacWhisper CLI supports
	// exporting transcripts with timestamps, this file-existence
	// branch can be deleted — the user can always download the
	// transcript fresh from Plaud. The branch exists today to
	// support the workflow: `plaud run --transcribe-only` →
	// manually export a timestamped JSON from the MacWhisper
	// desktop app → `plaud run --summarize-only --transcript-file
	// exported.json` (uses the local file, only fetches
	// highlights from Plaud).
	only := selected[0]
	switch _, statErr := os.Stat(transcriptPath); {
	case statErr == nil:
		fmt.Printf("→ using existing transcript file %s; fetching highlights only\n", transcriptPath)
	case errors.Is(statErr, os.ErrNotExist):
		fmt.Printf("→ downloading transcript for %s → %s\n", only.Filename, transcriptPath)
		if _, err := client.DownloadTranscript(ctx, only.ID, transcriptPath); err != nil {
			return fmt.Errorf("download transcript: %w", err)
		}
	default:
		return fmt.Errorf("transcript file: %w", statErr)
	}
	return nil
}

func newPlaudAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Manage Plaud authentication",
	}
	cmd.AddCommand(newPlaudAuthSetupCmd(), newPlaudAuthValidateCmd())
	return cmd
}

func newPlaudAuthSetupCmd() *cobra.Command {
	return &cobra.Command{
		Use:           "setup",
		Short:         "Prompt for a Plaud bearer token and save it to the config file",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Print(plaudSetupInstructions)
			fmt.Print("Bearer token: ")
			token, err := readLine(os.Stdin)
			if err != nil {
				return fmt.Errorf("read token: %w", err)
			}
			if err := plaud.SaveToken(token); err != nil {
				return err
			}
			path, _ := config.Path()
			fmt.Printf("✓ saved token to %s\n", path)
			return nil
		},
	}
}

func newPlaudAuthValidateCmd() *cobra.Command {
	return &cobra.Command{
		Use:           "validate",
		Short:         "Check that the saved Plaud bearer token is still valid",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := plaud.NewClient()
			if err != nil {
				if errors.Is(err, plaud.ErrMissing) {
					return errors.New("missing bearer token, please run `audio2note plaud auth setup`")
				}
				return err
			}
			if err := c.Validate(cmd.Context()); err != nil {
				return errors.New("bearer token expired, please run `audio2note plaud auth setup`")
			}
			fmt.Println("token verified!")
			return nil
		},
	}
}

func readLine(r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", errors.New("no input")
	}
	return strings.TrimSpace(sc.Text()), nil
}
