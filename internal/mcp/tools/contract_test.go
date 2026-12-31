package tools

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/voice-scribe/internal/mcp/toolerr"
	"github.com/nlink-jp/voice-scribe/internal/transcript"
)

// ADR-030 §7: the server against the three probe clients.
func TestAgainstTheProbeClients(t *testing.T) {
	tooltest.ProbeMatrix(t, func(t testing.TB) *mcptool.Server {
		wd := testResolver(t)
		jobs := NewJobs()
		t.Cleanup(func() { jobs.Stop(); jobs.Wait(5 * time.Second) })
		return buildServer(t, &Deps{WorkDir: wd, Jobs: jobs, Transcribe: &fakeTranscriber{}})
	})
}

// ADR-021 §10: transcribe returns paths and requires work_dir, and no schema
// or description holds a retired spelling. (Closed schemas, naming exactly
// their argument structs, are checked when the tools are registered.)
func TestTheSchemaContract(t *testing.T) {
	tooltest.SchemaContract(t, newHarness(t).ms, tooltest.Contract{PathTools: []string{"transcribe"}})
}

// Arguments are refused by name before any work: an unknown name, one in
// another case (the old decoder let Audio through as audio), a wrong type, a
// required one left out, and an empty value. Codes are compared whole
// (ADR-0015).
func TestArgumentsAreRefusedByName(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		tool string
		args map[string]any
		code string
		arg  string
	}{
		{"transcribe", map[string]any{"work_dir": h.root, "audio": "meeting.m4a", "speed": 2}, toolerr.CodeInvalidArguments, "speed"},
		{"transcribe", map[string]any{"work_dir": h.root, "Audio": "meeting.m4a"}, toolerr.CodeInvalidArguments, "Audio"},
		{"transcribe", map[string]any{"work_dir": h.root, "audio": 7}, toolerr.CodeInvalidArguments, "audio"},
		{"transcribe", map[string]any{"work_dir": h.root}, toolerr.CodeMissingArgument, "audio"},
		{"transcribe", map[string]any{"work_dir": h.root, "audio": ""}, toolerr.CodeInvalidArguments, "audio"},
		{"transcribe", map[string]any{"work_dir": h.root, "audio": "meeting.m4a", "format": "docx"}, toolerr.CodeInvalidArguments, "format"},
		{"check_job", map[string]any{}, toolerr.CodeMissingArgument, "job_id"},
		{"check_job", map[string]any{"job_id": ""}, toolerr.CodeInvalidArguments, "job_id"},
		{"list_models", map[string]any{"scope": "everything"}, toolerr.CodeInvalidArguments, "scope"},
		{"list_models", map[string]any{"verbose": true}, toolerr.CodeInvalidArguments, "verbose"},
		{"get_usage", map[string]any{"verbose": true}, toolerr.CodeInvalidArguments, "verbose"},
	} {
		_, err := h.callMeta(t, c.tool, c.args, nil)
		var te *mcptool.Error
		if !errors.As(err, &te) || te.Code != c.code || te.Details["argument"] != c.arg {
			t.Errorf("%s %v: %v, want %s naming %q", c.tool, c.args, err, c.code, c.arg)
		}
	}
	if !h.deps.Jobs.Wait(0) {
		t.Error("a refused call started a job")
	}
}

// blockingTranscriber holds every transcription until release is closed.
type blockingTranscriber struct{ release chan struct{} }

func (b *blockingTranscriber) Transcribe(ctx context.Context, _ Request, _ func(float64, string)) (transcript.Result, error) {
	<-b.release
	return transcriptOf("こんにちは。"), nil
}

// Beyond 128 live jobs a transcription is refused at once rather than left
// waiting, and after the server stops none is taken (ADR-0015).
func TestTooManyJobsAndShuttingDown(t *testing.T) {
	b := &blockingTranscriber{release: make(chan struct{})}
	h := newHarnessWith(t, func(d *Deps) { d.Transcribe = b })
	args := map[string]any{"audio": "meeting.m4a", "work_dir": h.root, "format": "text"}
	for i := 0; i < 128; i++ {
		h.call(t, "transcribe", args)
	}
	if err := h.callErr(t, "transcribe", args); !isCode(err, toolerr.CodeTooManyJobs) {
		t.Errorf("the 129th: %v, want %s", err, toolerr.CodeTooManyJobs)
	}
	close(b.release)
	h.deps.Jobs.Stop()
	if !h.deps.Jobs.Wait(10 * time.Second) {
		t.Fatal("the jobs did not end")
	}
	if err := h.callErr(t, "transcribe", args); !isCode(err, toolerr.CodeShuttingDown) {
		t.Errorf("after stopping: %v, want %s", err, toolerr.CodeShuttingDown)
	}
}

// panickingTranscriber panics once, then transcribes.
type panickingTranscriber struct{ done bool }

func (p *panickingTranscriber) Transcribe(context.Context, Request, func(float64, string)) (transcript.Result, error) {
	if !p.done {
		p.done = true
		panic("boom")
	}
	return transcriptOf("こんにちは。"), nil
}

// A transcriber that panics fails its job; the server and the next job go on
// (mcptool/job recovers it; ADR-0015).
func TestAPanicFailsTheJobOnly(t *testing.T) {
	h := newHarnessWith(t, func(d *Deps) { d.Transcribe = &panickingTranscriber{} })
	args := map[string]any{"audio": "meeting.m4a", "work_dir": h.root, "format": "text"}
	if st := h.await(t, h.call(t, "transcribe", args)); st.State != "failed" || st.Error == nil || st.Error.Code != toolerr.CodeTranscribeFailed {
		t.Fatalf("status = %+v", st)
	}
	if st := h.await(t, h.call(t, "transcribe", args)); st.State != "done" {
		t.Errorf("the next job: %+v", st)
	}
}
