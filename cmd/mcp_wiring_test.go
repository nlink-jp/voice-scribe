package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/voice-scribe/internal/config"
	"github.com/nlink-jp/voice-scribe/internal/mcp/toolerr"
	"github.com/nlink-jp/voice-scribe/internal/mcp/tools"
	"github.com/nlink-jp/voice-scribe/internal/store"
)

// wiringContext builds a runtimeContext over a real registry in a temp dir —
// Add verifies the model file exists, so each named model gets one.
func wiringContext(t *testing.T, cfg config.Config, models ...store.Model) *mcpTranscriber {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		m.Path = filepath.Join(dir, m.Name+".bin")
		if err := os.WriteFile(m.Path, []byte("not a model"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := st.Add(m); err != nil {
			t.Fatal(err)
		}
	}
	return &mcpTranscriber{rt: &runtimeContext{Config: cfg, Store: st}}
}

// TestMCPHonoursTheVADRequestAndTheConfig pins the wiring ADR-0009 restored:
// the MCP path resolves VAD with the same flag-or-config expression as the
// CLI. Before it, `vad = true` in the config was silently ignored over MCP —
// while Threads from the same table was honoured — and no request field could
// turn VAD on either.
func TestMCPHonoursTheVADRequestAndTheConfig(t *testing.T) {
	vad := store.Model{Name: "silero-vad", Kind: store.KindVAD}
	var cfgOn config.Config
	cfgOn.Transcribe.VAD = true

	for name, tc := range map[string]struct {
		cfg     config.Config
		req     tools.Request
		wantVAD bool
	}{
		"requested":      {req: tools.Request{VAD: true}, wantVAD: true},
		"config default": {cfg: cfgOn, wantVAD: true},
		"neither asks":   {},
	} {
		t.Run(name, func(t *testing.T) {
			m := wiringContext(t, tc.cfg, vad)
			params, err := m.engineParams(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if got := params.VADModelPath != ""; got != tc.wantVAD {
				t.Fatalf("VADModelPath = %q, want set: %v", params.VADModelPath, tc.wantVAD)
			}
			if tc.wantVAD && !strings.HasSuffix(params.VADModelPath, "silero-vad.bin") {
				t.Errorf("VADModelPath = %q, want the installed VAD model", params.VADModelPath)
			}
		})
	}
}

// A VAD request without the model has to fail the way classify() recognises
// as model_not_found: by mentioning `models pull`.
func TestMCPVADWithoutTheModelNamesThePull(t *testing.T) {
	m := wiringContext(t, config.Config{})
	_, err := m.engineParams(tools.Request{VAD: true})
	if err == nil {
		t.Fatal("engineParams succeeded without a VAD model installed")
	}
	if !strings.Contains(err.Error(), "models pull") {
		t.Errorf("error %q should tell the caller to run `models pull`", err)
	}
}

func TestMCPEngineParamsCarryTheRequest(t *testing.T) {
	var cfg config.Config
	cfg.Transcribe.Threads = 6
	m := wiringContext(t, cfg)

	params, err := m.engineParams(tools.Request{
		Language: "ja", Prompt: "会議", OffsetSec: 1.5, DurationSec: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	if params.Language != "ja" || params.Prompt != "会議" || params.OffsetSec != 1.5 || params.DurationSec != 30 {
		t.Errorf("request fields lost: %+v", params)
	}
	if params.Threads != 6 {
		t.Errorf("Threads = %d, want the configured 6", params.Threads)
	}
}

// The server's own wiring judges every workspace directory: a workspace_id
// that puts the workspace in a credential directory beneath a valid work_dir
// (~/.config + gh) is refused, and so is the server's own data directory as a
// work_dir.
func TestTheServersWiringJudgesWorkspaceDirectories(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	cfg := filepath.Join(home, ".config")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	r, ws := workDirAndWorkspaces()
	var te *mcptool.Error
	if _, err := ws.EnsureUnder(cfg, "gh"); !errors.As(err, &te) || te.Code != toolerr.CodeWorkDirDenied {
		t.Errorf("EnsureUnder(~/.config, gh) = %v, want %s", err, toolerr.CodeWorkDirDenied)
	}
	data := serverDataDir()
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Validate(data); !errors.As(err, &te) || te.Code != toolerr.CodeWorkDirDenied {
		t.Errorf("Validate(server data dir) = %v, want %s", err, toolerr.CodeWorkDirDenied)
	}
}

// work_dir_required carries this server's sentence, word for word as before
// the migration, through the resolver the server wires (ADR-0015).
func TestTheWiredResolverSaysWhyWorkDirIsRequired(t *testing.T) {
	r, _ := workDirAndWorkspaces()
	_, err := r.Resolve(context.Background(), "")
	want := "work_dir is required: pass the absolute path of a directory you can read back " +
		"(your session or working directory). Results come back as paths, and a path you cannot open is worth nothing."
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code != toolerr.CodeWorkDirRequired || te.Message != want {
		t.Errorf("err = %v\nwant %s: %s", err, toolerr.CodeWorkDirRequired, want)
	}
}

// The drain bound is how long a cancelled job may take to unwind before the
// process exits.
func TestTheJobDrainIsThirtySeconds(t *testing.T) {
	if jobDrain != 30*time.Second {
		t.Errorf("jobDrain = %v, want 30s", jobDrain)
	}
}
