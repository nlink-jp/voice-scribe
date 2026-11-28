package cmd

import (
	"context"
	"time"

	"github.com/nlink-jp/mcptool/workdir"
	"github.com/nlink-jp/pathguard"
	pgwd "github.com/nlink-jp/pathguard/workdir"

	"github.com/nlink-jp/voice-scribe/internal/audio"
	"github.com/nlink-jp/voice-scribe/internal/catalog"
	"github.com/nlink-jp/voice-scribe/internal/config"
	"github.com/nlink-jp/voice-scribe/internal/diarize"
	"github.com/nlink-jp/voice-scribe/internal/engine"
	"github.com/nlink-jp/voice-scribe/internal/mcp/tools"
	"github.com/nlink-jp/voice-scribe/internal/mcp/workspace"
	"github.com/nlink-jp/voice-scribe/internal/store"
	"github.com/nlink-jp/voice-scribe/internal/transcript"
)

// workDirAndWorkspaces builds the work-directory resolver and the workspace
// manager that judges every workspace directory with it — the one place the
// server wires them, so a test can hold the wiring rather than a copy of it.
func workDirAndWorkspaces() (workdir.Resolver, *workspace.Manager) {
	r := workdir.New(pgwd.Options{
		Protected:    []pathguard.Place{pathguard.ServerDir(serverDataDir(), "")},
		RequiredHint: requiredHint,
	})
	return r, workspace.NewManager(r.CheckBeneath)
}

// requiredHint is this server's sentence for work_dir_required: why the
// directory has to be one the caller can read back.
const requiredHint = "Results come back as paths, and a path you cannot open is worth nothing."

// serverDataDir is this server's own data directory (the model store). It is
// refused as a work directory: a caller naming it would have the server write
// transcripts in among the models, and the point of the work directory is that
// it is the caller's, not ours (ADR-0010).
func serverDataDir() string {
	env := config.OSEnv()
	return store.DefaultDataDir(env.Getenv, env.Home)
}

// mcpTranscriber adapts the CLI's transcription path to the MCP tool interface.
//
// It deliberately opens and closes a session per call rather than keeping a
// model resident. Two transcriptions never overlap — the job manager has one
// worker — so the only thing residency would buy is skipping a reload between
// calls, at the cost of holding half a gigabyte indefinitely in a server that
// may sit idle for hours. Making it resident is a change to consider once
// there is a measurement saying the reload matters.
type mcpTranscriber struct {
	rt *runtimeContext
}

func newMCPTranscriber(rt *runtimeContext) tools.Transcriber {
	return &mcpTranscriber{rt: rt}
}

func (m *mcpTranscriber) Transcribe(ctx context.Context, req tools.Request, report func(float64, string)) (transcript.Result, error) {
	model, err := m.rt.Store.Resolve(req.Model, m.rt.Config.DefaultModel, req.Language)
	if err != nil {
		return transcript.Result{}, err
	}
	params, err := m.engineParams(req)
	if err != nil {
		return transcript.Result{}, err
	}

	report(0, "decoding")
	decoded, err := audio.Decode(req.Audio)
	if err != nil {
		return transcript.Result{}, err
	}
	// whisper.cpp cannot be interrupted once it runs, so the cancellation is
	// looked at between the stages: a cancelled job stops at the next one
	// and its result is not written (server-migration §5).
	if err := ctx.Err(); err != nil {
		return transcript.Result{}, err
	}

	report(0.05, "loading "+model.Name)
	session, err := engine.Open(model.Path)
	if err != nil {
		return transcript.Result{}, err
	}
	defer session.Close()
	if err := ctx.Err(); err != nil {
		return transcript.Result{}, err
	}

	started := time.Now()
	report(0.1, "transcribing")
	result, err := session.Transcribe(decoded.Samples, params, func(pct int) {
		// Transcription owns the middle of the bar; decoding and diarization
		// take the ends.
		report(0.1+float64(pct)/100*0.6, "transcribing")
	})
	if err != nil {
		return transcript.Result{}, err
	}

	if err := ctx.Err(); err != nil {
		return transcript.Result{}, err
	}

	var translated []transcript.Timed
	if req.Translate {
		report(0.7, "translating")
		second, err := session.Transcribe(decoded.Samples, withTranslate(params), nil)
		if err != nil {
			return transcript.Result{}, err
		}
		for _, s := range second.Segments {
			translated = append(translated, transcript.Timed{Start: s.Start, End: s.End, Text: s.Text})
		}
	}

	if err := ctx.Err(); err != nil {
		return transcript.Result{}, err
	}

	var turns []transcript.SpeakerTurn
	if req.Diarize {
		report(0.85, "identifying speakers")
		turns, err = m.diarize(decoded, req)
		if err != nil {
			return transcript.Result{}, err
		}
	}
	report(0.98, "writing")

	return assembleTranscript(assembly{
		Source:       req.Audio,
		Model:        model,
		Decoded:      decoded,
		Result:       result,
		Translated:   translated,
		Turns:        turns,
		SpeakerHints: req.SpeakerHints,
		Elapsed:      time.Since(started),
		Translate:    req.Translate,
	}), nil
}

// engineParams builds the whisper parameters for one request, resolving VAD
// with the same flag-or-config expression the CLI uses. It is a separate
// method so that resolution is testable without a runtime: this wiring is
// where the config's `vad = true` was once silently ignored (ADR-0009).
func (m *mcpTranscriber) engineParams(req tools.Request) (engine.Params, error) {
	vadPath, err := resolveVAD(m.rt, req.VAD || m.rt.Config.Transcribe.VAD)
	if err != nil {
		return engine.Params{}, err
	}
	return engine.Params{
		Language:     req.Language,
		Prompt:       req.Prompt,
		Threads:      m.rt.Config.Transcribe.Threads,
		OffsetSec:    req.OffsetSec,
		DurationSec:  req.DurationSec,
		VADModelPath: vadPath,
	}, nil
}

func (m *mcpTranscriber) diarize(decoded audio.Audio, req tools.Request) ([]transcript.SpeakerTurn, error) {
	segmentation, embedding, err := m.rt.Store.ResolveDiarization()
	if err != nil {
		return nil, err
	}

	threshold := req.SpeakerThreshold
	if threshold == 0 && req.Speakers == 0 {
		threshold = m.rt.Config.Diarize.Threshold
	}

	// Same slice the transcription covered — see diarizeSlice for why both the
	// cut and the shift are needed.
	return diarizeSlice(decoded, segmentation.Path, embedding.Path, diarize.Params{
		NumSpeakers: req.Speakers,
		Threshold:   threshold,
		Threads:     m.rt.Config.Transcribe.Threads,
	}, req.OffsetSec, req.DurationSec, nil)
}

// listModelsView backs the list_models tool with the same views that back
// `models list --json`, so the two never disagree about what is installed.
func listModelsView(rt *runtimeContext, scope string) (any, error) {
	installed, err := rt.Store.List()
	if err != nil {
		return nil, err
	}

	installedViews := make([]installedView, 0, len(installed))
	for _, m := range installed {
		installedViews = append(installedViews, viewOf(m))
	}
	catalogViews := make([]catalogView, 0)
	for _, e := range catalog.All() {
		catalogViews = append(catalogViews, catalogViewOf(e, isInstalled(installed, e.Name)))
	}

	switch scope {
	case "catalog":
		return catalogViews, nil
	case "all":
		return map[string]any{"installed": installedViews, "catalog": catalogViews}, nil
	default:
		return installedViews, nil
	}
}
