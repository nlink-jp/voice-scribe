# voice-scribe

[English README](README.md)

macOS 向けのローカル音声文字起こし。
[whisper.cpp](https://github.com/ggml-org/whisper.cpp) で音声を文字起こしする CLI と、
音声を扱えないモデルで動くエージェントに同じ能力を渡す MCP サーバー。

API キー不要。音声はマシンの外に出ません。

## 目的

音声を聞けないモデルで動くエージェントも、録音を読む必要はあります。クラウド API に
送れば分単位で課金され、音声は他人のディスクに置かれます。voice-scribe は同じ仕事を
ローカルで行い、出力は
[gem-transcribe](https://github.com/nlink-jp/gem-transcribe) と互換のエンベロープなので、
後段のツールはクラウド版・ローカル版のどちらも同一のパーサで読めます。

## 動作要件

- Apple Silicon Mac（**darwin/arm64 専用** — CGO + Metal はクロスコンパイル不可）
- ソースからビルドする場合: Go、cmake、Xcode コマンドラインツール

## インストール

```bash
brew install nlink-jp/tap/voice-scribe
```

ソースからビルドする場合:

```bash
git clone --recurse-submodules https://github.com/nlink-jp/voice-scribe.git
cd voice-scribe
make build-engine
```

`make build-engine` は先に whisper.cpp を静的ライブラリとしてビルドするため、初回は
数分かかります。生成物は `dist/` 配下の単一自己完結バイナリで、システムフレームワーク
以外のランタイム依存はありません。

## 使い方

モデルを導入してから文字起こしします:

```bash
voice-scribe models pull large-v3-turbo
```

```bash
voice-scribe transcribe meeting.m4a --lang ja
```

既定では JSON を stdout に出力します。タイムスタンプ付きで、エンベロープは
gem-transcribe と互換です。進捗は stderr に出るので、文字起こし結果をそのまま
パイプに流せます。

その他の形式・オプション:

```bash
voice-scribe transcribe interview.mp4 -f srt -o interview.srt
```

| フラグ | 内容 |
|---|---|
| `-m, --model` | モデル指定。省略時は `--lang` に合うモデル、次に設定の既定モデルが選ばれる |
| `--lang` | 入力言語（ISO 639-1）。省略時は自動判定 |
| `--translate` | 英訳も生成。whisper の translate は別デコードなので音声を 2 回通し、タイムスタンプでマージする |
| `--prompt` | デコーダへの文脈。**羅列ではなく文で書く** — 下記参照 |
| `-f, --format` | `json`（既定）/ `text` / `md` / `srt` / `vtt` |
| `--offset` / `--duration` | 音声の一部だけを処理 |
| `--vad` | 無音区間をゲートしてハルシネーションを抑制。`models pull silero-vad` が必要 |
| `--diarize` | 誰が話しているかをラベル付け。話者分離モデル 2 本が必要 |
| `--speakers` | 話者数が分かっているときに固定する |
| `--speaker-threshold` | 話者数不明時のクラスタリング距離。小さいほど分割されやすい |
| `--speaker-hint` | A/B/C の代わりに使う名前。登場順に割り当てる |
| `-q, --quiet` | stderr への進捗表示を止める |

話者ラベルを付けるには、話者分離モデル 2 本を導入して `--diarize` を付けます:

```bash
voice-scribe models pull pyannote-segmentation-3 && voice-scribe models pull campplus-speaker-embedding
```

```bash
voice-scribe transcribe meeting.m4a --lang ja --diarize --speaker-hint 田中,佐藤
```

話者分離は 2 つのモデルの協働です（一方が話者交代を見つけ、もう一方がどの交代が同一人物
かを判断する）。**失敗は両方向に起きます。**

**全員が 1 話者に統合された場合**は、`--speakers` で人数を固定するか
`--speaker-threshold` を既定の 0.5 より**下げて**ください（分割されやすくなる）。

**逆に話者が異常に多い場合**（数十人、その多くが 1 回しか喋らない）は、人数を固定するか
閾値を 0.5 より**上げて**ください（統合されやすくなる）。後者は **BGM が途切れず鳴っている
素材**で典型的に起こります — 埋め込みモデルが「音楽＋声」から特徴を取るため、同一人物の
ベクトルが散ってしまうためです。実測では、BGM が全編に入った 39 分のドラマ音源で既定値は
93 話者を返し、0.9 で妥当な結果になりました。

過剰分割が疑われるときは**警告を出します**（転記自体はどちらでも正常な形で出てくるため、
他に気づく手段がありません）。

### モデルの選び方

既定は `large-v3-turbo` で、これは日本語でも同じです。評判ではなく**実測で選びました** —
この機械で JSUT と ReazonSpeech の文字誤り率が低く、Common Voice では
`kotoba-whisper-v2.0` に負けますがその差は誤差の範囲です。BGM が全編に入った 39 分の
音源で測ったことも含め、比較の全体は
[docs/ja/adr/0008-japanese-default-model.ja.md](docs/ja/adr/0008-japanese-default-model.ja.md)
にあります。

`kotoba-whisper-v2.0` はカタログに残っており `--model` で選べます。**設定ファイルに
すでに書かれている `default_model` は、既定の変更では書き換わりません。**

### 転記が「正常な形のまま間違っている」とき

whisper は文脈を見失うと**同じ一文を繰り返し続けます**。多くは音声ではなく音楽や雑音の
上で起こります。反復ループの下にある音声は誤認識されたのではなく**丸ごと欠落**していて、
しかも結果の見た目は何も変わりません — セグメントは並び、時刻はもっともらしく、JSON は
妥当です。voice-scribe は**連続回数・飲み込まれた秒数・音声中のどこで始まったか**を
警告として出します。

対処は `--vad` ですが、代償があります。BGM が全編に入った音源では、テストした両モデルの
ループがすべて消えた一方で**転記の約 3 分の 1 も消えました** — 音楽に重なった音声を
VAD が非音声と判定するためです。**雑音が多いと分かっている素材に対して使うものであって、
既定にするものではありません。**

**較正は全編ではなく一部で行ってください。** `--offset` / `--duration` は話者分離にも
効くので、数分ぶんで閾値を探せます:

```bash
voice-scribe transcribe long.wav --lang ja --diarize --offset 300 --duration 300 --speaker-threshold 0.9
```

カタログの全モデルは SHA256 で pin されており、ダウンロード時に検証されます。
差し替えられたファイルは解析されず拒否されます。導入済みのモデルは
`voice-scribe models verify` で検証でき、結果は記録されます。`models list` は
各エントリが検証済みかを表示します — 何を検証していないか言えない一覧は、
それ自体が保証のように読めてしまうためです。

### `--prompt` の書き方

`--prompt` は whisper の initial prompt です。**語彙を宣言するものではなくデコーダを
条件付けるもの**で、内容より**書き方のほうが結果を左右します**。想定される話し方の
レジスタで、録音の内容を1〜2文で書いてください。

```bash
voice-scribe transcribe meeting.m4a --lang ja \
  --prompt "社内の定例ミーティングの録音です。新機能のリリース時期とテスト計画について話しています。"
```

**名前をカンマで並べたものは逆効果です。** 日本語音源で実測したところ、名詞の羅列は
prompt なしでは正しく取れていた行を壊し（prompt 中の語が無関係な行に混入した）、
同じ音源に文の形で与えた場合は prompt なしで落ちていた行が復元されました
（失われていた人名を含む）。

**特定の聞き間違いを直す用途には使えません。** これが一番期待される用途ですが、上記の
音源で苗字が一貫して化けるケースに対し、正しい表記を含む prompt を 4 通り
（漢字・カタカナ・羅列・文中で使用）試してもいずれも直らず、一部は他の正しい行を
犠牲にしました。prompt が効くのはレジスタと文脈であって、音響モデルの聞き取りではありません。
**固有名詞の揺れは転記後に、文脈を持つ側で直すもの**と考えてください。

**下手な prompt は悪化させます。** 長い音源に適用する前に `--offset`/`--duration` で
一部を切り出して比較してください。

`voice-scribe models list --catalog` で導入可能なモデル（日本語特化・多言語、
サイズとライセンス付き）を一覧できます。`voice-scribe doctor` はバイナリに
リンクされているランタイムと ggml バックエンドを、ランタイム自身から読み取って
報告します。

## MCP サーバーとして使う

`voice-scribe mcp` は stdio 上で Model Context Protocol を話し、音声を扱えない
モデルで動くエージェントに録音を読む手段を与えます。クライアントには
`voice-scribe mcp` というコマンドとして登録してください（引数は不要です）。

ツールは 4 本: `get_usage` / `transcribe` / `check_job` / `list_models`。文字起こしは
非同期で、`transcribe` が返すジョブ ID を `check_job` でポーリングします。短い転記は
`max_bytes`（既定 65536、`0` で無制限）までレスポンスに載って返り、上限が落とした分は
`omitted_bytes` に正確に計上されます。ファイルはどちらの場合も書かれ、全文を保持します。

呼び出しには必ず `work_dir` — エージェント自身が読み戻せるディレクトリの絶対パス — を
渡します。転記はそこに書かれます。録音はそこに置いても、読める場所なら絶対パスで
どこを指しても構いません（その場で読み、コピーしません。`~/.ssh` のような資格情報・
エージェント制御の位置だけは、どんな綴りで渡しても、ファイルがあってもなくても同じ答えで
拒否します。判定は
[nlink-jp/pathguard](https://github.com/nlink-jp/pathguard) が行います）。`work_dir` は必須で既定値はありません
（呼び出し側が開けない場所に書かれた転記は、成功した無意味な呼び出しです）。すべてのパスは
カーネルによってその中に封じ込められます。ワークスペースディレクトリ自体も `work_dir`
配下の実ディレクトリでなければなりません: `<work_dir>/<workspace_id>` にシンボリック
リンクが仕掛けられていれば、それを辿らずに拒否するので、指定したディレクトリの外に
転記が書かれることはありません。`get_usage` が完全なマニュアルを返すので、
エージェントは最初の文字起こしの前に一度呼ぶべきです。
別の Unicode 正規化の名前とハードリンクはまだ通る。限界は [ADR-0013](docs/ja/adr/0013-pathguard.ja.md) に挙げる。

**モデルのダウンロードは意図的に MCP から使えません** — 数百 MB の取得は端末にいる人間の
判断です。`voice-scribe models pull` を使ってください。VAD モデルも同じです:
`transcribe` は `vad` 引数を取り、config の `vad = true` も効きますが、`silero-vad` の
導入だけは端末で行います。

設計の全体は
[docs/ja/voice-scribe-rfp.ja.md](docs/ja/voice-scribe-rfp.ja.md)（正本）にあります。

MCP の新旧両方の時代を話します。2026-07-28 版（`server/discover` で探る
クライアント）と、それより前の `initialize` の握手（2025-11-25・2025-06-18・
2024-11-05）を、組織の共通モジュール [nlink-jp/mcp](https://github.com/nlink-jp/mcp)
で話します。SIGINT・SIGTERM で、動いているジョブを取り消してきれいに止まります。
パイプで流し込んだ要求には、入力の終わりで終了する前にすべて答えます。
（[ADR-0014](docs/ja/adr/0014-mcp-through-nlink-jp-mcp.ja.md)）

ツールの作法は [nlink-jp/mcptool](https://github.com/nlink-jp/mcptool) から取ります。
引数はツールが動く前に読み（名前は大文字小文字まで一致させる）、引数の誤りは
`invalid_arguments`（無いときは `missing_argument`）で、`details.argument` に名前が
入ります。`check_job` の状態は `queued`・`running`・`done`・`failed`・`cancelled`
です。待ちと実行中が 128 あると、`transcribe` は `too_many_jobs` を返します。
（[ADR-0015](docs/ja/adr/0015-tool-conventions-through-mcptool.ja.md)）

## 設定

[`config.example.toml`](config.example.toml) を
`~/.config/voice-scribe/config.toml` にコピーして編集してください。環境変数がファイルを
上書きし、`--config` が両方を上書きします。

## ライセンス

MIT — [LICENSE](LICENSE) を参照。

このバイナリは第三者のパーミッシブライセンスのコードを静的リンクしています。各ライセンスが
要求する著作権表示を以下に保持します:

- [whisper.cpp](https://github.com/ggml-org/whisper.cpp) — MIT © 2023-2026 The ggml authors
- [ggml](https://github.com/ggml-org/ggml) — MIT © 2023-2026 The ggml authors
- [sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx) — Apache-2.0, The k2-fsa authors
- [ONNX Runtime](https://github.com/microsoft/onnxruntime) — MIT © Microsoft Corporation

モデルは同梱せずダウンロードする形で、それぞれ独自のライセンスを持ちます: pyannote
segmentation は MIT © 2022 CNRS、3D-Speaker の埋め込みモデルは Apache-2.0 です。
導入済みモデルのライセンスは `voice-scribe models list` で確認できます。
