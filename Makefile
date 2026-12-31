BINARY  := voice-scribe
DIST    := dist
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/nlink-jp/voice-scribe/cmd.Version=$(VERSION)

# The real transcription runtime (whisper.cpp + ggml + Metal) is linked in only
# under the `cgo_whisper` build tag. `make build-engine` builds the whisper.cpp
# static libraries first (via `deps`, which needs cmake + the Metal toolchain),
# then links them into a single Go binary. Without the tag, `make build`
# produces a binary whose engine reports ErrNoRuntime — useful for scaffold work
# and toolchain-less machines.

W_DIR   := third_party/whisper.cpp
W_BUILD := $(W_DIR)/build
W_LIB   := $(W_BUILD)/src/libwhisper.a

# Speaker diarization is a second native runtime (sherpa-onnx on ONNX Runtime)
# behind its own tag, so a machine that cannot fetch the ONNX Runtime archive
# still gets a working transcription binary.
S_DIR   := third_party/sherpa-onnx
S_BUILD := $(S_DIR)/build
S_LIB   := $(S_BUILD)/lib/libsherpa-onnx-c-api.a

TAGS := cgo_whisper cgo_sherpa

# whisper.cpp's Go bindings carry their own go.mod, so `./...` already skips
# them and PKGS is currently identical to it. Kept as insurance: image-forge
# needed exactly this filter because sd.cpp's vendored swig bindings were *not*
# a nested module, and an upstream that drops its go.mod would break `go test`
# here the same way.
PKGS := $(shell go list ./... 2>/dev/null | grep -v '/third_party/')

# macOS Developer ID signing / notarization (see scripts/).
CODESIGN_IDENTITY ?= Developer ID Application
NOTARY_PROFILE    ?= nlink-jp-notary

.PHONY: build build-engine build-all package verify-release deps test fmt vet clean clean-deps vuln

## build: scaffold binary (no transcription runtime)
build:
	@mkdir -p $(DIST)
	CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY) .

## build-engine: full binary with both native runtimes statically linked
build-engine: deps
	@mkdir -p $(DIST)
	@# go build does not look at the static libraries: with only those changed it
	@# keeps the binary that is already there, linked against the old ones.
	@rm -f $(DIST)/$(BINARY)
	CGO_ENABLED=1 go build -trimpath -tags "$(TAGS)" -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY) .

# Parallel compile jobs for the native runtimes. Bounded on purpose: a bare `-j`
# starts one compiler per translation unit at once and takes every core. Override
# with `make deps JOBS=8`.
JOBS ?= 4

# __FILE__ in the C++ sources is this machine's absolute path; -trimpath reaches
# Go code only, so the compiler is told to write ~ for the home directory.
# cmake keeps the flags a tree was configured with, so a tree configured without
# this one is out of date even though its library exists: it is built again.
# Objective-C has cmake flags of its own; the Metal backends are written in it.
PREFIX_MAP  := -ffile-prefix-map=$(HOME)=~
PREFIX_ARGS := $(foreach l,C CXX OBJC OBJCXX,-DCMAKE_$(l)_FLAGS="$(PREFIX_MAP)")
stale_tree   = $(shell grep -qs "^CMAKE_OBJCXX_FLAGS:.*$(PREFIX_MAP)" $(1)/CMakeCache.txt || echo rebuild-stale-tree)

.PHONY: rebuild-stale-tree
rebuild-stale-tree:

## deps: build both native runtimes into static libraries
deps: $(W_LIB) $(S_LIB)

# GGML_METAL_EMBED_LIBRARY=ON compiles the Metal shader source into the library,
# which is what keeps the release a single self-contained binary — without it the
# runtime looks for a ggml-metal.metal file next to the executable at load time.
$(W_LIB): $(call stale_tree,$(W_BUILD))
	@rm -f $@
	cmake -S $(W_DIR) -B $(W_BUILD) -DCMAKE_BUILD_TYPE=Release $(PREFIX_ARGS) \
		-DBUILD_SHARED_LIBS=OFF -DGGML_METAL=ON -DGGML_METAL_EMBED_LIBRARY=ON \
		-DWHISPER_BUILD_EXAMPLES=OFF -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_SERVER=OFF
	cmake --build $(W_BUILD) --config Release -j $(JOBS)

# sherpa-onnx fetches a prebuilt ONNX Runtime static archive during configure,
# and cmake's own downloader fails at it on this toolchain. The archive is
# pulled with curl into the build tree first, where sherpa-onnx's cmake looks
# for a local copy before reaching for the network. The URL and hash are read
# out of the submodule rather than restated here, so they follow it when it is
# updated -- and the hash is checked, because upstream's pin has already gone
# stale against a re-published asset once (see ADR-0002).
#
# The extraction deliberately avoids parentheses: make counts them inside
# $(shell ...) and a regex containing one silently breaks the whole Makefile.
ORT_CMAKE = $(S_DIR)/cmake/onnxruntime-osx-arm64-static.cmake
ORT_URL   = $(shell grep -m1 'set.onnxruntime_URL' $(ORT_CMAKE) | cut -d'"' -f2)
ORT_HASH  = $(shell grep -m1 'set.onnxruntime_HASH' $(ORT_CMAKE) | cut -d'"' -f2 | cut -d= -f2)
ORT_ZIP   = $(S_BUILD)/$(notdir $(ORT_URL))

$(ORT_ZIP):
	@mkdir -p $(S_BUILD)
	@echo "fetching $(notdir $(ORT_URL))"
	@curl -fsSL --retry 3 -o $(ORT_ZIP) "$(ORT_URL)"
	@echo "$(ORT_HASH)  $(ORT_ZIP)" | shasum -a 256 -c - \
		|| (rm -f $(ORT_ZIP); echo "ONNX Runtime archive failed its checksum; see ADR-0002"; exit 1)

$(S_LIB): $(ORT_ZIP) $(call stale_tree,$(S_BUILD))
	@rm -f $@
	cmake -S $(S_DIR) -B $(S_BUILD) -DCMAKE_BUILD_TYPE=Release $(PREFIX_ARGS) \
		-DBUILD_SHARED_LIBS=OFF -DSHERPA_ONNX_ENABLE_PYTHON=OFF \
		-DSHERPA_ONNX_ENABLE_TESTS=OFF -DSHERPA_ONNX_ENABLE_CHECK=OFF \
		-DSHERPA_ONNX_ENABLE_PORTAUDIO=OFF -DSHERPA_ONNX_ENABLE_JNI=OFF \
		-DSHERPA_ONNX_ENABLE_C_API=ON -DSHERPA_ONNX_ENABLE_WEBSOCKET=OFF \
		-DSHERPA_ONNX_ENABLE_BINARY=OFF -DSHERPA_ONNX_BUILD_C_API_EXAMPLES=OFF \
		-DSHERPA_ONNX_ENABLE_TTS=OFF -DSHERPA_ONNX_ENABLE_SPEAKER_DIARIZATION=ON
	cmake --build $(S_BUILD) --config Release -j $(JOBS)

## build-all: release binary. This tool is CGO + Metal, so Apple Silicon
## (darwin/arm64) ONLY — cross-compilation is impossible (Metal has no
## Linux/Windows/amd64 target), a deliberate scope decision (see the RFP).
build-all: build-engine
	@scripts/codesign-darwin.sh $(DIST)/$(BINARY) "$(CODESIGN_IDENTITY)" "$(BINARY)"

## vuln: known vulnerabilities in the modules and the standard library this
## build uses (govulncheck). `package` depends on it, so a release cannot be
## built past a finding. It needs the network, and its database changes under
## an unchanged tree: a finding can appear without a commit. It scans what the
## release links: the packages `make test` covers, under both runtime tags.
## That needs the runtimes' headers from the submodules, not the built libraries.
vuln:
	govulncheck -tags "$(TAGS)" $(PKGS)

## package: signed + notarized release zip (canonical binary + README + LICENSE
## inside, per the org Release Archive Standard).
package: vuln build-all
	@cd $(DIST) && cp ../README.md ../LICENSE . \
		&& zip -j $(BINARY)-$(VERSION)-darwin-arm64.zip $(BINARY) README.md LICENSE \
		&& rm -f README.md LICENSE
	@scripts/notarize-darwin.sh $(DIST)/$(BINARY)-$(VERSION)-darwin-arm64.zip "$(NOTARY_PROFILE)"

## verify-release: refuse to release a zip that is un-notarized, stale, does
## not unpack, does not run, or holds a build from another tag. Every step
## fails closed; only the spctl line is informational.
verify-release:
	@test -f "dist/$(BINARY)-$(VERSION)-darwin-arm64.zip.notarized" || { \
		echo "verify-release: FAIL — $(BINARY)-$(VERSION)-darwin-arm64.zip has no notarization marker."; \
		echo "  make package must end with '[notarize] ...: Accepted'. Do not upload this zip."; \
		exit 1; }
	@test "dist/$(BINARY)-$(VERSION)-darwin-arm64.zip.notarized" -nt "dist/$(BINARY)-$(VERSION)-darwin-arm64.zip" || { \
		echo "verify-release: FAIL — the zip was rebuilt after its marker (re-run make package)."; \
		exit 1; }
	@tmp=$$(mktemp -d); rc=0; \
		if ! unzip -oq "dist/$(BINARY)-$(VERSION)-darwin-arm64.zip" -d "$$tmp"; then \
			echo "verify-release: FAIL — the zip does not unpack. Do not upload it."; rc=1; \
		elif ! out=$$("$$tmp/$(BINARY)" --version 2>&1); then \
			echo "verify-release: FAIL — the packaged binary does not run:"; \
			echo "  $$out"; rc=1; \
		elif ! printf '%s\n' "$$out" | grep -qF "$(VERSION)"; then \
			echo "verify-release: FAIL — the packaged binary reports \"$$out\", not $(VERSION)."; \
			echo "  The zip holds a build from another tag (re-run make package)."; rc=1; \
		else \
			echo "  $$out"; \
			spctl -a -vv -t install "$$tmp/$(BINARY)" 2>&1 | head -2 || true; \
		fi; \
		rm -rf "$$tmp"; \
		exit $$rc
	@scripts/verify-build-paths.py "dist" "$(VERSION)"
	@echo "verify-release: OK ($(VERSION), notarized, unpacks, runs, reports its version)"

test:
	go test $(PKGS)

## test-engine: run the suite against the real runtimes (needs `make deps`)
test-engine: deps
	go test -tags "$(TAGS)" $(PKGS)

fmt:
	go fmt $(PKGS)

vet:
	go vet $(PKGS)

clean:
	rm -rf $(DIST)

## clean-deps: remove both native build trees
clean-deps:
	rm -rf $(W_BUILD) $(S_BUILD)

BREW_KIND := formula
BREW_DESC := Local speech-to-text engine and MCP server
include scripts/release-brew.mk
