package cmd

import (
	"reflect"
	"testing"

	"github.com/nlink-jp/mcptool/serve"
)

// `voice-scribe mcp` puts JSON-RPC on stdout, so a single stray line from
// anywhere — this program, a linked C library, a dependency added years from
// now — corrupts the protocol. The claim is mcptool's serve.GuardStdout: it
// takes a private handle on the real stdout (fd 1) and points fd 1 at stderr,
// so a leak becomes noise in a log instead of a broken session. mcptool tests
// that mechanism in a child process, where repointing fd 1 is safe; this
// test holds the server to it (ADR-0015).
func TestTheStdoutClaimIsMcptoolsGuard(t *testing.T) {
	if reflect.ValueOf(mcpClaim).Pointer() != reflect.ValueOf(serve.GuardStdout).Pointer() {
		t.Error("mcpClaim is not serve.GuardStdout")
	}
}
