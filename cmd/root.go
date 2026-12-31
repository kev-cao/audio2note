// Package cmd wires the cobra root command, parses flags, and hands off to the
// pipeline.
package cmd

import (
	// Blank-import adapters so their init() registers them. Adding a new
	// adapter = new package + one line here.
	_ "audio2note/internal/adapters/claudecode"
	_ "audio2note/internal/adapters/macwhisper"
	_ "audio2note/internal/adapters/opencode"
	_ "audio2note/internal/adapters/resembleenhance"
	_ "audio2note/internal/adapters/whisperx"
	"audio2note/internal/audiostitch"
	"audio2note/internal/config"
	"audio2note/internal/denoiser"
	"audio2note/internal/enhancer"
	"audio2note/internal/pipeline"
	"audio2note/internal/summarizer"
	"audio2note/internal/transcriber"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/shlex"
	"github.com/spf13/cobra"
)

// defaultDenoiser / defaultEnhancer are resolved from their registries when
// --denoise / --enhance-audio are set. There's a single adapter today (it
// satisfies both); future --denoiser / --enhancer selection flags would slot in
// alongside these the way --transcriber does.
const (
	defaultDenoiser = "resemble-enhance"
	defaultEnhancer = "resemble-enhance"
)

// defaultTranscriptName is the transcript's file name inside the run's work
// dir when --transcript-file isn't given.
const defaultTranscriptName = "transcript.json"

type flags struct {
	transcriber           string
	summarizer            string
	transcriptFile        string
	obsidian              bool
	obsidianVault         string
	outputFile            string
	transcribeOnly        bool
	summarizeOnly         bool
	transcriberArgs       string
	transcriberNoDefaults bool
	summarizerArgs        string
	summarizerNoDefaults  bool
	appendPrompt          string
	editSpeakerLabels     bool
	denoise               bool
	enhanceAudio          bool
	// basePrompt is not a flag; it's populated from config (config.Effective's
	// BasePrompt) by applyConfig and flows into pipeline.Options.BasePrompt.
	basePrompt string
	// noRename is set only by the `plaud run` subcommand; the root command
	// never reads it. Lives here so addPipelineFlags can share the struct.
	noRename bool
}

func newRootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audio2note",
		Short: "Transcribe one or more audio files and summarize them into meeting notes.",
	}
	cmd.AddCommand(newRunCmd(), newPlaudCmd(), newConfigCmd(), newRunnerCmd(), newServeCmd())
	return cmd
}

// newRunCmd builds the `run` subcommand: the local audio-file flow. It mirrors
// `plaud run` so the two sources have the same `<source> run` shape.
func newRunCmd() *cobra.Command {
	var f flags
	cmd := &cobra.Command{
		Use:           "run <audio-file>...",
		Short:         "Transcribe one or more local audio files and summarize them into meeting notes. Multiple files are stitched in the order given.",
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Effective()
			if err != nil {
				return err
			}
			if err := applyConfig(cmd, &f, cfg); err != nil {
				return err
			}
			return run(cmd.Context(), args, f, cfg, cmd.Flags().Changed("obsidian-vault"))
		},
	}
	addPipelineFlags(cmd, &f)
	return cmd
}

// addPipelineFlags registers the shared pipeline flags on cmd. Used by the
// root command (local audio file flow) and by `plaud run` (Plaud source flow).
func addPipelineFlags(cmd *cobra.Command, f *flags) {
	addRegistryFlag(cmd, &f.transcriber, "transcriber", "t", config.DefaultTranscriber, "Transcriber adapter to use", transcriber.Names)
	addRegistryFlag(cmd, &f.summarizer, "summarizer", "s", config.DefaultSummarizer, "Summarizer adapter to use", summarizer.Names)
	cmd.Flags().StringVarP(&f.transcriptFile, "transcript-file", "f", "", "Path to the transcript file (defaults to "+defaultTranscriptName+" in a new per-run directory under the OS temp dir)")
	cmd.Flags().BoolVarP(&f.obsidian, "obsidian", "O", false, "Write notes to the Obsidian vault configured as obsidianVault in the config file")
	cmd.Flags().StringVar(&f.obsidianVault, "obsidian-vault", "", "Explicit Obsidian vault path (implies --obsidian)")
	cmd.Flags().StringVarP(&f.outputFile, "output-file", "o", "", "If set, instructs the summarizer to use this exact file name; otherwise the summarizer chooses")
	cmd.Flags().BoolVarP(&f.transcribeOnly, "transcribe-only", "T", false, "Run only the transcriber (skip summarization)")
	cmd.Flags().BoolVarP(&f.summarizeOnly, "summarize-only", "S", false, "Run only the summarizer on an existing transcript file (skip transcription)")
	cmd.Flags().StringVar(&f.transcriberArgs, "transcriber-args", "", "Extra args to forward to the transcriber CLI (shell-quoted, e.g. \"--model whisper-large --stream\")")
	cmd.Flags().BoolVar(&f.transcriberNoDefaults, "transcriber-no-defaults", false, "Skip the transcriber adapter's hardcoded extra flags")
	cmd.Flags().StringVar(&f.summarizerArgs, "summarizer-args", "", "Extra args to forward to the summarizer CLI (shell-quoted, e.g. \"--model claude-sonnet-4-6\")")
	cmd.Flags().BoolVar(&f.summarizerNoDefaults, "summarizer-no-defaults", false, "Skip the summarizer adapter's hardcoded extra flags")
	cmd.Flags().StringVarP(&f.appendPrompt, "append-prompt", "p", "", "Extra text appended to the summarizer's base prompt (e.g. \"Use bullet points and keep it under 200 words.\"). To change the base prompt itself, set basePrompt in the config file (see 'audio2note config help basePrompt').")
	cmd.Flags().BoolVarP(&f.editSpeakerLabels, "edit-speaker-labels", "e", false, "Open an interactive TUI between transcribe and summarize to rename speaker labels in the transcript")
	cmd.Flags().BoolVar(&f.denoise, "denoise", false, "Denoise speech (via the `"+defaultDenoiser+"` CLI, denoiser only) before transcription")
	cmd.Flags().BoolVar(&f.enhanceAudio, "enhance-audio", false, "(experimental) Full `"+defaultEnhancer+"` speech restoration before transcription. Generative — can alter words and hurt transcription accuracy; slow. Prefer --denoise.")

	cmd.MarkFlagsMutuallyExclusive("transcribe-only", "summarize-only")
	// At most one of these: --denoise and --enhance-audio both preprocess audio
	// (full enhance already denoises), and neither makes sense with --summarize-only.
	cmd.MarkFlagsMutuallyExclusive("denoise", "enhance-audio", "summarize-only")
}

func run(
	ctx context.Context, audioArgs []string, f flags, cfg config.Config, vaultFlagSet bool,
) error {
	// Fast-fail before stitching if --denoise/--enhance-audio's tools are missing.
	if err := validateAudioProcessing(f); err != nil {
		return err
	}
	if f.summarizeOnly && f.transcriptFile == "" {
		return fmt.Errorf("--summarize-only requires --transcript-file")
	}
	workDir, err := newWorkDir(f)
	if err != nil {
		return err
	}
	audioPath, err := resolveAudioFiles(ctx, audioArgs, f, workDir)
	if err != nil {
		return err
	}
	transcriptPath, err := resolveTranscriptPath(f, workDir)
	if err != nil {
		return err
	}
	opts, err := buildOptions(f, cfg, audioPath, transcriptPath, vaultFlagSet)
	if err != nil {
		return err
	}
	opts.WorkDir = workDir
	// The local-file flow never renames anything on Plaud, so we ignore the
	// returned Result (RequestTitle stays false here).
	_, err = pipeline.Run(ctx, opts)
	return err
}

// applyConfig fills flags the user did NOT set explicitly with values from cfg
// (the effective config = defaults overlaid with the file). Explicit flags always
// win — a field is only overwritten when cmd.Flags().Changed(name) is false.
// config-provided adapter names are validated against the registries here so a
// hand-edited config.json surfaces a clear error up front. The vault is resolved
// separately (resolveVault) because it also weighs --obsidian/env.
func applyConfig(cmd *cobra.Command, f *flags, cfg config.Config) error {
	if !cmd.Flags().Changed("transcriber") && cfg.DefaultTranscriber != "" {
		if _, err := transcriber.Get(cfg.DefaultTranscriber); err != nil {
			return fmt.Errorf("config defaultTranscriber: %w", err)
		}
		f.transcriber = cfg.DefaultTranscriber
	}
	if !cmd.Flags().Changed("summarizer") && cfg.DefaultSummarizer != "" {
		if _, err := summarizer.Get(cfg.DefaultSummarizer); err != nil {
			return fmt.Errorf("config defaultSummarizer: %w", err)
		}
		f.summarizer = cfg.DefaultSummarizer
	}
	// basePrompt has no flag; config (effective, so at least the default) is its
	// only source.
	f.basePrompt = cfg.BasePrompt
	return nil
}

// resolveAudioFiles reads the positional audio file arguments. Returns empty
// when the caller is in `--summarize-only` mode (no audio needed). For a
// single argument, returns its absolute path. For multiple arguments, stitches
// them in order via ffmpeg into workDir and returns the stitched file's path.
func resolveAudioFiles(ctx context.Context, audioArgs []string, f flags, workDir string) (string, error) {
	if f.summarizeOnly {
		if len(audioArgs) > 0 {
			return "", fmt.Errorf("--summarize-only does not accept audio file arguments (got %d)", len(audioArgs))
		}
		return "", nil
	}
	if len(audioArgs) == 0 {
		return "", fmt.Errorf("audio file is required (unless --summarize-only is set)")
	}

	abs := make([]string, len(audioArgs))
	for i, a := range audioArgs {
		p, err := filepath.Abs(a)
		if err != nil {
			return "", fmt.Errorf("resolve audio file %q: %w", a, err)
		}
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("audio file %q: %w", a, err)
		}
		abs[i] = p
	}

	if len(abs) == 1 {
		return abs[0], nil
	}

	ext := strings.ToLower(filepath.Ext(abs[0]))
	stitched := filepath.Join(workDir, "stitched"+ext)
	fmt.Printf("→ stitching %d audio files → %s\n", len(abs), stitched)
	if err := audiostitch.Stitch(ctx, abs, stitched); err != nil {
		return "", err
	}
	return stitched, nil
}

// newWorkDir creates a directory under the OS temp dir for one run's
// intermediate files: the default transcript, downloaded and stitched audio,
// and denoised or enhanced audio. Each run gets its own directory so
// concurrent runs never share these paths. The directory is left in place so
// the transcript can be fed to a later --summarize-only run. Returns "" without
// creating anything when f names an existing transcript to summarize, since
// nothing else is written in that mode.
func newWorkDir(f flags) (string, error) {
	if f.summarizeOnly && f.transcriptFile != "" {
		return "", nil
	}
	dir, err := os.MkdirTemp("", "audio2note-"+time.Now().Format("20060102-150405")+"-*")
	if err != nil {
		return "", fmt.Errorf("create work dir: %w", err)
	}
	return dir, nil
}

// resolveTranscriptPath picks the transcript file path: --transcript-file if
// set, otherwise defaultTranscriptName inside workDir. Always returned as an
// absolute path.
func resolveTranscriptPath(f flags, workDir string) (string, error) {
	p := f.transcriptFile
	if p == "" {
		p = filepath.Join(workDir, defaultTranscriptName)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve transcript file: %w", err)
	}
	return abs, nil
}

// buildOptions resolves the registry-looked-up transcriber / summarizer, the
// vault, the shlex-split args, and assembles a fully-populated
// pipeline.Options. The caller is responsible for setting source-specific
// fields like Highlights afterward.
func buildOptions(
	f flags, cfg config.Config, audioPath, transcriptPath string, vaultFlagSet bool,
) (pipeline.Options, error) {
	tr, err := transcriber.Get(f.transcriber)
	if err != nil {
		return pipeline.Options{}, fmt.Errorf("transcriber: %w", err)
	}
	sum, err := summarizer.Get(f.summarizer)
	if err != nil {
		return pipeline.Options{}, fmt.Errorf("summarizer: %w", err)
	}
	var den denoiser.Denoiser
	if f.denoise {
		den, err = denoiser.Get(defaultDenoiser)
		if err != nil {
			return pipeline.Options{}, fmt.Errorf("denoiser: %w", err)
		}
	}
	var enh enhancer.Enhancer
	if f.enhanceAudio {
		enh, err = enhancer.Get(defaultEnhancer)
		if err != nil {
			return pipeline.Options{}, fmt.Errorf("enhancer: %w", err)
		}
	}
	vault, err := resolveVault(f, cfg, vaultFlagSet)
	if err != nil {
		return pipeline.Options{}, err
	}
	transcriberArgs, err := splitArgs(f.transcriberArgs)
	if err != nil {
		return pipeline.Options{}, fmt.Errorf("--transcriber-args: %w", err)
	}
	summarizerArgs, err := splitArgs(f.summarizerArgs)
	if err != nil {
		return pipeline.Options{}, fmt.Errorf("--summarizer-args: %w", err)
	}
	return pipeline.Options{
		AudioFile:             audioPath,
		Denoiser:              den,
		Enhancer:              enh,
		Transcriber:           tr,
		Summarizer:            sum,
		TranscriptFile:        transcriptPath,
		OutputFile:            f.outputFile,
		ObsidianVault:         vault,
		SkipTranscribe:        f.summarizeOnly,
		SkipSummarize:         f.transcribeOnly,
		TranscriberArgs:       transcriberArgs,
		TranscriberNoDefaults: f.transcriberNoDefaults,
		SummarizerArgs:        summarizerArgs,
		SummarizerNoDefaults:  f.summarizerNoDefaults,
		ExtraPrompt:           f.appendPrompt,
		BasePrompt:            f.basePrompt,
		EditSpeakerLabels:     f.editSpeakerLabels,
	}, nil
}

// validateAudioProcessing resolves the denoiser/enhancer and checks its
// external tools are available when --denoise/--enhance-audio is set, so callers
// can fast-fail before doing expensive work (downloading, stitching). The two
// flags are mutually exclusive, so at most one branch runs. A no-op when neither
// flag is set.
func validateAudioProcessing(f flags) error {
	if f.denoise {
		d, err := denoiser.Get(defaultDenoiser)
		if err != nil {
			return fmt.Errorf("denoiser: %w", err)
		}
		return d.Validate()
	}
	if f.enhanceAudio {
		e, err := enhancer.Get(defaultEnhancer)
		if err != nil {
			return fmt.Errorf("enhancer: %w", err)
		}
		return e.Validate()
	}
	return nil
}

// splitArgs runs a shell-style split over s. Empty input returns nil.
func splitArgs(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}
	return shlex.Split(s)
}

// resolveVault picks the Obsidian vault path according to the rules (explicit
// flags always beat config):
//  1. --obsidian-vault wins outright (and implies --obsidian).
//  2. --obsidian uses config's obsidianVault; an unset config vault is an error.
//  3. config's obsidianVault, when set, enables vault output on its own.
//  4. None of the above: empty string (no vault output).
func resolveVault(f flags, cfg config.Config, vaultFlagSet bool) (string, error) {
	if vaultFlagSet {
		if f.obsidianVault == "" {
			return "", fmt.Errorf("--obsidian-vault requires a non-empty path")
		}
		return f.obsidianVault, nil
	}
	if f.obsidian {
		if cfg.ObsidianVault == "" {
			return "", fmt.Errorf("--obsidian requires obsidianVault to be set in config (run `audio2note config set obsidianVault <path>`) or pass --obsidian-vault")
		}
		return cfg.ObsidianVault, nil
	}
	if cfg.ObsidianVault != "" {
		return cfg.ObsidianVault, nil
	}
	return "", nil
}

func Execute() {
	if err := newRootCmd().ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
