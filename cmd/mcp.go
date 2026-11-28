package cmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/nlink-jp/voice-scribe/internal/engine"
	"github.com/nlink-jp/voice-scribe/internal/mcp/job"
	"github.com/nlink-jp/voice-scribe/internal/mcp/mcpserver"
	"github.com/nlink-jp/voice-scribe/internal/mcp/tools"
	"github.com/nlink-jp/voice-scribe/internal/mcp/transport"
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Serve transcription over MCP (stdio)",
	Long: `mcp speaks the Model Context Protocol over stdin/stdout, giving an agent whose
model cannot process audio a way to read recordings.

Four tools: get_usage, transcribe, check_job, list_models. Transcription is
asynchronous — transcribe returns a job_id that check_job polls.`,
	Args: cobra.NoArgs,
	RunE: runMCP,
}

func init() {
	rootCmd.AddCommand(mcpCmd)
}

func runMCP(cmd *cobra.Command, args []string) error {
	// SIGINT and SIGTERM cancel the server's ctx: running calls and jobs are
	// cancelled and Serve returns within the protocol layer's shutdown grace.
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := notifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	rt, err := newRuntimeContext()
	if err != nil {
		return err
	}

	// stdout is the JSON-RPC transport from here on. Take a private duplicate
	// of it and point fd 1 at stderr, so that anything which writes to "stdout"
	// — this program, a linked C library, a dependency added in five years —
	// lands in the log rather than corrupting the protocol.
	//
	// This is the second layer of the defence; the first is engine's log
	// callbacks, installed below. image-forge shipped a stdout leak from a
	// native library once, and one layer was not enough to catch it.
	protocolOut, err := mcpClaim()
	if err != nil {
		return err
	}
	defer protocolOut.Close()

	// The runtime's own chatter goes to the real stderr. Nothing routes it to
	// the transport, and nothing is dropped silently.
	engine.SetLogHandler(func(level engine.LogLevel, text string) {
		if level >= engine.LogWarn {
			fmt.Fprintln(os.Stderr, text)
		}
	})

	// Jobs run under a ctx of their own beneath the server's, cancelled and
	// drained once Serve returns (drainJobs).
	jobCtx, cancelJobs := context.WithCancel(ctx)
	workDir, ws := workDirAndWorkspaces()
	deps := &tools.Deps{
		WS:         ws,
		WorkDir:    workDir,
		Transcribe: newMCPTranscriber(rt),
		ListModels: func(scope string) (any, error) { return listModelsView(rt, scope) },
		Jobs:       job.NewManager(jobCtx),
		MaxBytes:   rt.Config.MCP.MaxBytes,
	}

	srv := mcpserver.New("voice-scribe", Version, transport.NewStdioTransport(mcpStdin, protocolOut), nil)
	srv.SetInstructions(tools.Instructions)
	tools.Register(srv, deps)

	// Serve returns nil for EOF and for a signal's cancellation.
	err = srv.Serve(ctx)
	drainJobs(cancelJobs, deps.Jobs, slog.Default())
	return err
}

// jobDrain bounds how long the server waits, on its way out, for a cancelled
// job to finish its own cleanup.
const jobDrain = 30 * time.Second

// drainJobs cancels the jobs and waits for the one running to unwind, so it
// finishes its cleanup before the process exits or what it uses is freed. A
// client that closed stdin can no longer collect a job's result, so EOF
// cancels them as a signal does.
func drainJobs(cancel context.CancelFunc, jobs interface{ Wait(time.Duration) bool }, logger *slog.Logger) {
	cancel()
	if !jobs.Wait(jobDrain) {
		logger.Warn("a cancelled job did not finish within the drain bound", "bound", jobDrain)
	}
}

// notifyContext is signal.NotifyContext, mcpStdin the process's stdin and
// mcpClaim the stdout claim; tests stand in for them.
var (
	notifyContext           = signal.NotifyContext
	mcpStdin      io.Reader = os.Stdin
	mcpClaim                = claimStdout
)

// claimStdout duplicates the real stdout for exclusive use by the transport and
// redirects fd 1 to stderr.
//
// Returning an *os.File rather than writing through fd 1 is the point: after
// this call there is no way to reach the protocol stream except through the
// returned handle.
func claimStdout() (*os.File, error) {
	fd, err := syscall.Dup(int(os.Stdout.Fd()))
	if err != nil {
		return nil, fmt.Errorf("duplicate stdout for the MCP transport: %w", err)
	}
	if err := syscall.Dup2(int(os.Stderr.Fd()), int(os.Stdout.Fd())); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("redirect stdout to stderr: %w", err)
	}
	return os.NewFile(uintptr(fd), "mcp-stdout"), nil
}
