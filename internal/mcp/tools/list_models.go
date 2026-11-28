package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/voice-scribe/internal/mcp/toolerr"
)

// listModelsArgs are list_models' arguments; their names are its schema's.
type listModelsArgs struct {
	Scope string `json:"scope"`
}

func registerListModels(ms *mcptool.Server, d *Deps) error {
	return mcptool.Add(ms, mcptool.Tool{
		Name: "list_models",
		Description: "List models: what is installed, what the catalog offers, or both. " +
			"Downloading is deliberately not exposed here — models run to hundreds of megabytes, " +
			"so `voice-scribe models pull <name>` is a decision for the operator at a terminal. " +
			"Use this to find out what is already available, and to name the model in a transcribe call.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "scope": {"type": "string", "enum": ["installed", "catalog", "all"], "description": "Default installed"}
  },
  "additionalProperties": false
}`),
	}, func(_ context.Context, in listModelsArgs) (any, error) {
		if in.Scope == "" {
			in.Scope = "installed"
		}
		switch in.Scope {
		case "installed", "catalog", "all":
		default:
			return nil, argErr("scope", fmt.Sprintf("scope %q is not one of installed, catalog, all", in.Scope))
		}
		if d.ListModels == nil {
			return nil, mcptool.NewError(toolerr.CodeWorkspaceFailed, "model listing is not wired up")
		}
		return d.ListModels(in.Scope)
	})
}
