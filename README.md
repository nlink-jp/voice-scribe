# voice-scribe

[日本語版 README](README.ja.md)

Local speech-to-text for macOS: a CLI that transcribes audio with
[whisper.cpp](https://github.com/ggml-org/whisper.cpp), and an MCP server that
hands the same capability to an agent whose model cannot process audio.

No API key. No audio leaves the machine.

## Why

An agent driven by a model that cannot hear still needs to read recordings.
Sending them to a cloud API costs money per minute and puts the audio on someone
else's disk. voice-scribe does the same job locally, and emits an envelope
compatible with [gem-transcribe](https://github.com/nlink-jp/gem-transcribe) so
downstream tools parse cloud and local transcripts with one parser.

## Requirements

- Apple Silicon Mac (**darwin/arm64 only** — CGO + Metal cannot cross-compile)
- To build from source: Go, cmake, and the Xcode command line tools

## Installation

```bash
brew install nlink-jp/tap/voice-scribe
```

Or build from source:

```bash
git clone --recurse-submodules https://github.com/nlink-jp/voice-scribe.git
cd voice-scribe
make build-engine
```

`make build-engine` compiles whisper.cpp into static libraries first, so the
first build takes a few minutes. The result is a single self-contained binary in
`dist/` — no runtime dependency beyond the system frameworks.

## Usage

Install a model, then transcribe:

```bash
voice-scribe models pull large-v3-turbo
```

```bash
voice-scribe transcribe meeting.m4a --lang ja
```

Output is JSON on stdout by default, with timestamps and an envelope compatible
with gem-transcribe. Progress goes to stderr, so piping the transcript is safe.

Other formats and options:

```bash
voice-scribe transcribe interview.mp4 -f srt -o interview.srt
```

| Flag | What it does |
|---|---|
| `-m, --model` | Pick a model. Without it, a model matching `--lang` is chosen, then the configured default |
| `--lang` | Input language (ISO 639-1). Detected when omitted |
| `--translate` | Also produce English. Whisper's translate task is a separate decode, so this runs the audio through twice and merges by timestamp |
| `--prompt` | Context for the decoder. Write it as a sentence, not a keyword list — see below |
| `-f, --format` | `json` (default), `text`, `md`, `srt`, `vtt` |
| `--offset` / `--duration` | Transcribe a slice of the audio |
| `--vad` | Gate silence, suppressing hallucinated text. Needs `models pull silero-vad` |
| `--diarize` | Label who is speaking. Needs the two diarization models |
| `--speakers` | Pin the speaker count when you know it |
| `--speaker-threshold` | Clustering distance when the count is unknown; lower splits more readily |
| `--speaker-hint` | Names to use instead of A/B/C, in order of first appearance |
| `-q, --quiet` | No progress on stderr |

To label who is speaking, install the two diarization models and add `--diarize`:

```bash
voice-scribe models pull pyannote-segmentation-3 && voice-scribe models pull campplus-speaker-embedding
```

```bash
voice-scribe transcribe meeting.m4a --lang ja --diarize --speaker-hint Tanaka,Sato
```

Diarization is two models working together — one finds speaker changes, the
other decides which changes belong to the same person — and it can fail in
either direction.

If everyone comes back merged into **one** speaker, pin the count with
`--speakers` or *lower* `--speaker-threshold`. If it comes back with implausibly
**many** — dozens of people, most speaking once — pin the count or *raise* the
threshold above its 0.5 default. Continuous background music is the usual cause
of the second: the embedding model sees music mixed with voice, so one person's
embeddings scatter. voice-scribe prints a warning when the count looks like
over-splitting, because the transcript is well-formed either way.

### Choosing a model

`large-v3-turbo` is the default, for Japanese as well as everything else. It was
picked by measurement rather than by reputation: on this machine it has the
lower character error rate on JSUT and on ReazonSpeech, and loses to
`kotoba-whisper-v2.0` on Common Voice by a margin too small to call. The
comparison, including what was measured on a 39-minute recording with
continuous background music, is in
[docs/en/adr/0008-japanese-default-model.md](docs/en/adr/0008-japanese-default-model.md).

`kotoba-whisper-v2.0` is still in the catalog; `--model` reaches it. A
`default_model` already written to your config file is not touched by the change
of default.

### When the transcript is well-formed and wrong

Whisper repeats one line over and over when it loses the thread — usually over
music or noise rather than over speech. The audio under a repetition loop is not
mistranscribed, it is **missing**, and nothing about the result looks unusual:
the segments are there, the timestamps are plausible, the JSON validates.
voice-scribe prints a warning naming the run, the seconds it swallowed, and
where in the audio it starts.

`--vad` is the usual remedy, but it is not free: on a recording with continuous
background music it removed every loop from both models tested and also removed
about a third of the transcript, because the VAD gates speech that sits on top
of music. Reach for it on a source you know to be noisy, not by default.

Calibrate on a slice rather than the whole file — `--offset` and `--duration`
apply to diarization too:

```bash
voice-scribe transcribe long.wav --lang ja --diarize --offset 300 --duration 300 --speaker-threshold 0.9
```

Every catalog model is pinned to a SHA256 and verified on download, so a
substituted file is refused rather than parsed. `voice-scribe models verify`
checks what is already installed and records the result; `models list` shows
which entries have been checked, because a listing that cannot say otherwise
reads as assurance.

### Writing a useful `--prompt`

`--prompt` is whisper's initial prompt: it conditions the decoder rather than
declaring a vocabulary, and **how it is phrased matters more than what is in
it**. Write a sentence or two describing the recording in the register you
expect to hear.

```bash
voice-scribe transcribe meeting.m4a --lang ja \
  --prompt "社内の定例ミーティングの録音です。新機能のリリース時期とテスト計画について話しています。"
```

A comma-separated list of names is not that. Measured on a Japanese recording, a
noun list broke lines that were correct without any prompt, while a sentence-form
prompt over the same audio recovered whole lines the unprompted run had dropped —
including a name it had lost. **It does not reliably fix a specific misheard
name**, which is what people most want it for: on that recording a surname came
out wrong every time, and four prompts containing the correct spelling — kanji,
katakana, listed, and used in a sentence — all still produced the wrong one, some
at the cost of correct lines elsewhere. The prompt shapes register and context,
not the acoustic model's ear; expect to fix stubborn names by editing the
transcript afterwards.

A bad prompt makes things worse, so try it on a slice with `--offset`/`--duration`
and compare before committing to a long file.

`voice-scribe models list --catalog` shows what can be installed —
Japanese-specialised models alongside multilingual ones, with sizes and
licenses. `voice-scribe doctor` reports the runtime linked into the binary and
the ggml backends it was compiled with, read from the runtime itself.

## As an MCP server

`voice-scribe mcp` speaks the Model Context Protocol over stdio, giving an agent
whose model cannot process audio a way to read recordings. Register it with your
client as the command `voice-scribe mcp`; it takes no arguments.

Four tools: `get_usage`, `transcribe`, `check_job`, `list_models`. Transcription
is asynchronous — `transcribe` returns a job id that `check_job` polls. The transcript comes back
in the result up to `max_bytes` (default 65536; `0` means no cap), with anything
past the cap counted exactly in `omitted_bytes`; the file is written either way
and holds all of it.

Every call names `work_dir`: the absolute path of a directory the agent can read
back, which is where transcripts are written. A recording may sit there, or be
named by an absolute path anywhere readable — it is read in place, never copied,
and only credential and agent-control locations such as `~/.ssh` are refused,
under any spelling and whether or not a file is there, with the same answer
either way ([nlink-jp/pathguard](https://github.com/nlink-jp/pathguard)
makes that judgement). `work_dir` is
required and has no default — a transcript written where the caller cannot open
it is a successful call and a useless one. Every path is confined to that
directory by the kernel, and the workspace directory itself must be a real
directory under `work_dir`: a symlink planted at `<work_dir>/<workspace_id>` is
refused rather than followed, so no transcript lands outside the directory you
named. `get_usage` returns the full manual; agents should call it once before
their first transcription.
Two spellings still get past it — a name in another Unicode normalisation and a hard link; the limits are listed in [ADR-0013](docs/en/adr/0013-pathguard.md).

Downloading models is deliberately **not** available over MCP — hundreds of
megabytes is a decision for whoever is at the terminal. Use
`voice-scribe models pull`. That includes the VAD model: `transcribe` takes a
`vad` argument and honours `vad = true` from the config, but installing
`silero-vad` stays at the terminal.

The full design is in [docs/en/voice-scribe-rfp.md](docs/en/voice-scribe-rfp.md)
(the Japanese edition is the source of truth).

The server speaks both eras of the MCP protocol: the 2026-07-28 revision
(clients that probe with `server/discover`) and the earlier `initialize`
handshake (2025-11-25, 2025-06-18, 2024-11-05), through the organization's
module [nlink-jp/mcp](https://github.com/nlink-jp/mcp). SIGINT and SIGTERM
stop it cleanly, cancelling the jobs in flight. Requests piped in are all
answered before the server exits at end of input.
([ADR-0014](docs/en/adr/0014-mcp-through-nlink-jp-mcp.md))

The tool conventions come from [nlink-jp/mcptool](https://github.com/nlink-jp/mcptool):
arguments are decoded before a tool runs (names match exactly, case included),
and an argument error is `invalid_arguments` — `missing_argument` for one left
out — naming the argument in `details.argument`. `check_job` reports `queued`,
`running`, `done`, `failed` or `cancelled`; with 128 transcriptions queued or
running, `transcribe` answers `too_many_jobs`.
([ADR-0015](docs/en/adr/0015-tool-conventions-through-mcptool.md))

## Configuration

Copy [`config.example.toml`](config.example.toml) to
`~/.config/voice-scribe/config.toml` and edit. Environment variables override
the file; `--config` overrides both.

## License

MIT — see [LICENSE](LICENSE).

This binary statically links third-party code under permissive licences, whose
copyright notices are retained here as those licences require:

- [whisper.cpp](https://github.com/ggml-org/whisper.cpp) — MIT © 2023-2026 The ggml authors
- [ggml](https://github.com/ggml-org/ggml) — MIT © 2023-2026 The ggml authors
- [sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx) — Apache-2.0, The k2-fsa authors
- [ONNX Runtime](https://github.com/microsoft/onnxruntime) — MIT © Microsoft Corporation

The models are downloaded rather than bundled, and carry their own licences:
pyannote segmentation is MIT © 2022 CNRS, and the 3D-Speaker embedding model is
Apache-2.0. `voice-scribe models list` shows the licence of everything installed.
