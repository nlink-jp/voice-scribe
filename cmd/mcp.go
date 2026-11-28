package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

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

	workDir, ws := workDirAndWorkspaces()
	deps := &tools.Deps{
		WS:         ws,
		WorkDir:    workDir,
		Transcribe: newMCPTranscriber(rt),
		ListModels: func(scope string) (any, error) { return listModelsView(rt, scope) },
		Jobs:       job.NewManager(ctx),
		MaxBytes:   rt.Config.MCP.MaxBytes,
	}

	srv := mcpserver.New("voice-scribe", Version, transport.NewStdioTransport(mcpStdin, protocolOut), nil)
	srv.SetInstructions(tools.Instructions)
	tools.Register(srv, deps)

	// Serve returns nil for EOF and for a signal's cancellation.
	return srv.Serve(ctx)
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
