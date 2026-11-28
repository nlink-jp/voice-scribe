package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/serve"
	"github.com/spf13/cobra"

	"github.com/nlink-jp/voice-scribe/internal/engine"
	"github.com/nlink-jp/voice-scribe/internal/mcp/tools"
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
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	rt, err := newRuntimeContext()
	if err != nil {
		return err
	}

	// stdout is the JSON-RPC transport from here on. Take a private duplicate
	// of it and point fd 1 at stderr, so that anything which writes to "stdout"
	// — this program, a linked C library, a dependency added in five years —
	// lands in the log rather than corrupting the protocol (mcptool's
	// serve.GuardStdout).
	//
	// This is the second layer of the defence; the first is engine's log
	// callbacks, installed below. image-forge shipped a stdout leak from a
	// native library once, and one layer was not enough to catch it.
	protocolOut, err := mcpClaim()
	if err != nil {
		return fmt.Errorf("duplicate stdout for the MCP transport: %w", err)
	}
	defer func() { _ = protocolOut.Close() }()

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
		Jobs:       tools.NewJobs(),
		MaxBytes:   rt.Config.MCP.MaxBytes,
	}
	srv, err := mcptool.New(mcptool.Info{Name: "voice-scribe", Version: Version, Instructions: tools.Instructions}, mcptool.Options{})
	if err != nil {
		return err
	}
	if err := tools.Register(srv, deps); err != nil {
		return err
	}

	// serve.Run cancels the server's ctx on SIGINT and SIGTERM, then stops the
	// jobs and waits up to jobDrain for the one running to unwind, so it
	// finishes its cleanup before the process exits or what it uses is freed.
	// A client that closed stdin can no longer collect a job's result, so EOF
	// stops them as a signal does (ADR-0015).
	return serve.Run(parent, srv, serve.Options{
		Stdin:        mcpStdin,
		Stdout:       protocolOut,
		Background:   []serve.Background{deps.Jobs},
		DrainTimeout: jobDrain,
	})
}

// jobDrain bounds how long the server waits, on its way out, for a cancelled
// job to finish its own cleanup.
const jobDrain = 30 * time.Second

// mcpStdin is the process's stdin and mcpClaim the stdout claim; tests stand
// in for them, and for the signal through serve.NotifyContext.
var (
	mcpStdin io.Reader = os.Stdin
	mcpClaim           = serve.GuardStdout
)
