package cmd

import (
	"audio2note/internal/runner"
	"audio2note/internal/transcriber"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

func newRunnerCmd() *cobra.Command {
	var listen string
	cmd := &cobra.Command{
		Use:   "runner",
		Short: "Run the native transcription service that the containerized API server calls",
		Long: "Runs MacWhisper on behalf of `audio2note serve`, which can't run it from inside a container. " +
			"Must run in a logged-in macOS session.",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t, err := transcriber.Get("macwhisper")
			if err != nil {
				return err
			}
			return listenAndServe(cmd.Context(), listen, runner.Handler(t, checkMacWhisper))
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:8485", "Address to listen on")
	return cmd
}

func checkMacWhisper(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "mw", "version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("mw version: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// listenAndServe serves h until ctx ends or the process is asked to stop.
// Request contexts are cancelled at shutdown so child processes exit too.
func listenAndServe(ctx context.Context, addr string, h http.Handler) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("listening on %s", addr)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// Close, not Shutdown: event streams never finish on their own.
	if err := srv.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
