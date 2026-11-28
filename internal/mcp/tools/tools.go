// Package tools implements the MCP tools exposed by `voice-scribe mcp`.
//
// The server is stateful and async: transcribe enqueues a job and returns a
// job_id, which check_job polls. Recordings live in a workspace the agent
// prepares, and transcripts are written under its output/ subdirectory.
//
// Unlike the image and audio servers this skeleton comes from, results are not
// strictly file-mediated. A transcript is text, and making an agent read a file
// to see three lines of it wastes a round trip. The result carries the text up
// to max_bytes and counts what the cap left out; the file is written either
// way, because it is the product. See resultFor.
package tools

import (
	"context"
	"log/slog"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/job"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/voice-scribe/internal/mcp/toolerr"
	"github.com/nlink-jp/voice-scribe/internal/mcp/workspace"
	"github.com/nlink-jp/voice-scribe/internal/transcript"
)

// Transcriber turns one recording into a transcript. It is an interface so
// tests can supply a fake and the protocol tests run under the plain (no-cgo)
// build; the production implementation loads whisper and, when asked, the
// diarization models.
//
// Transcribe is NOT safe for concurrent use — whisper keeps decoding state on
// its context, and two calls would also load gigabytes of model at once. The
// job manager serialises calls through a single worker.
type Transcriber interface {
	Transcribe(ctx context.Context, req Request, report func(fraction float64, message string)) (transcript.Result, error)
}

// Request is the engine-neutral transcription request. Paths are absolute and
// already verified to be regular files inside the workspace.
type Request struct {
	// Audio is the recording to transcribe.
	Audio string
	// Model is an installed model name; empty means resolve from Language and
	// the configured default.
	Model string
	// Language is an ISO 639-1 code; empty means detect.
	Language string
	// Translate additionally produces English, which costs a second decode.
	Translate bool
	// Prompt biases the decoder's vocabulary.
	Prompt string
	// VAD gates silent stretches through the voice-activity model, which the
	// wiring resolves to a model path the same way the CLI does — including
	// honouring the config default (ADR-0009).
	VAD bool
	// OffsetSec and DurationSec restrict the run to a slice of the audio.
	OffsetSec   float64
	DurationSec float64

	// Diarize labels who is speaking, which needs the diarization models.
	Diarize bool
	// Speakers pins the speaker count; zero works it out.
	Speakers int
	// SpeakerThreshold tunes clustering when the count is not pinned.
	SpeakerThreshold float64
	// SpeakerHints replaces A/B/C, in order of first appearance.
	SpeakerHints []string
}

// ModelLister returns the installed and/or catalog model views for the given
// scope ("installed"|"catalog"|"all"). It is injected rather than importing
// internal/cli, which would be an import cycle; the bootstrap wires in the same
// views that back `models list --json`.
type ModelLister func(scope string) (any, error)

// Deps carries the shared dependencies of all tools.
type Deps struct {
	// WS materializes workspaces under the caller's work directory.
	WS *workspace.Manager
	// WorkDir resolves and validates the per-call work directory. Build it
	// with mcptool/workdir.New; the zero value refuses every call.
	WorkDir workdir.Resolver
	// Transcribe performs the actual work (real engine or a test fake).
	Transcribe Transcriber
	// ListModels backs the list_models tool.
	ListModels ModelLister
	// Jobs tracks background transcriptions with one runner, in order
	// (mcptool/job; NewJobs builds it).
	Jobs *job.Manager[Progress]
	// MaxBytes caps how much of the transcript a result carries. It bounds
	// the response and nothing else — the transcript file is written either
	// way. Zero uses DefaultMaxBytes; a negative value means no cap.
	MaxBytes int
	// Logger is optional.
	Logger *slog.Logger
}

// Progress is a coarse view of how far a transcription has advanced.
type Progress struct {
	Fraction float64 `json:"fraction"`          // 0..1 (best-effort)
	Message  string  `json:"message,omitempty"` // e.g. "decoding audio"
}

// NewJobs is the job manager the server runs transcriptions on: one at a
// time, in the order submitted, which is what keeps two transcriptions from
// loading gigabyte models at the same time and from driving a whisper context
// concurrently. Jobs are not persisted: after a restart check_job answers
// job_not_found, and re-running transcribe is safe.
func NewJobs() *job.Manager[Progress] {
	return job.New[Progress](job.Options{Runners: 1})
}

// Register adds the tools to the MCP server, in the order tools/list shows
// them. mcptool checks each schema against its argument struct and decodes
// the arguments before a tool runs (ADR-0015).
func Register(ms *mcptool.Server, d *Deps) error {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Jobs == nil {
		d.Jobs = NewJobs()
	}
	for _, reg := range []func(*mcptool.Server, *Deps) error{registerGetUsage, registerTranscribe, registerCheckJob, registerListModels} {
		if err := reg(ms, d); err != nil {
			return err
		}
	}
	return nil
}

// retiredWorkDirNames are the spellings the work directory argument carried
// across the fleet before org ADR-021 settled on work_dir. They get no
// special treatment any more (ADR-0015): an argument by any of these names is
// unknown, like any other. The contract tests keep them out of the schemas.
var retiredWorkDirNames = []string{"workspace_root", "workspaceRoot", "workspace_dir"}

// argErr refuses the argument name inside a handler: the same code as a
// refusal at decoding, so a caller handles argument errors by one code.
func argErr(name, msg string) error {
	return mcptool.NewError(toolerr.CodeInvalidArguments, msg).With("argument", name)
}
