package transcribe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// HexCLIJSONVersion is the versioned JSON reply schema of the official Hex CLI
// that this package understands. Hex 3.9.1 documents and emits version 6.
// A different schema is reported as unsupported instead of guessed at.
const HexCLIJSONVersion = 6

const (
	defaultStatusTimeout   = 5 * time.Second
	statusCacheTTL         = 30 * time.Second
	maxCLIOutputBytes      = 1 << 20
	maxTranscriptRunes     = 8000
	maxStderrExcerptRunes  = 300
	hexProviderName        = "hex"
	hexTranscribeLang      = "ja"
	hexReasonMissing       = "Hexが見つかりません。Hexをインストールし、hexコマンドをPATHに追加してください。"
	hexReasonVersion       = "このHexは文字起こしCLIの出力形式に対応していません。Hex 3.9.1（CLI JSON version 6）を使用してください。"
	hexReasonModel         = "Hexの文字起こしモデルがインストールされていません。Hexで日本語対応モデルを選択してください。"
	hexReasonPreparing     = "Hexの文字起こしモデルを準備中です。準備が終わってから再度お試しください。"
	hexReasonModelUnknown  = "Hexのモデル状態を確認できませんでした。Hexの状態を確認してください。"
	hexNoSpeechUserMessage = "no speech was heard in the file; nothing to print"
)

// runner abstracts process execution so parsing and argument construction can
// be tested without installing Hex or running a real process.
type runner func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)

// Hex invokes the official Hex CLI (`hex model list --json`,
// `hex --version`, and `hex transcribe <file> --language ja --json`).
//
// It never starts, updates, or installs models; a stopped Hex is fine because
// `hex transcribe` is documented to work without the app running. The running
// Hex's already-loaded engine is reused by Hex itself when it is available.
type Hex struct {
	lookPath func(string) (string, error)
	run      runner

	mu        sync.Mutex
	cached    Status
	cachedAt  time.Time
	hasCached bool
}

// NewHex returns the real Hex CLI provider.
func NewHex() *Hex {
	return &Hex{lookPath: exec.LookPath, run: runProcess}
}

// NewHexWithRunner builds a Hex provider with injectable process functions,
// for tests only.
func NewHexWithRunner(lookPath func(string) (string, error), run runner) *Hex {
	return &Hex{lookPath: lookPath, run: run}
}

func runProcess(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	hideWindow(cmd)
	var stdout, stderr limitedBuffer
	stdout.limit = maxCLIOutputBytes
	stderr.limit = maxCLIOutputBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			return stdout.buf.Bytes(), stderr.buf.Bytes(), code, err
		}
		return stdout.buf.Bytes(), stderr.buf.Bytes(), -1, err
	}
	return stdout.buf.Bytes(), stderr.buf.Bytes(), code, nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		b.limit = maxCLIOutputBytes
	}
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
		} else {
			b.buf.Write(p)
		}
	}
	// Pretend the whole write succeeded so the child process is not killed just
	// because its output exceeded our cap; we keep only the bounded prefix.
	return len(p), nil
}

// hexModelStatus is the subset of `hex model status --language ja` we rely on.
// Hex prints one tab-separated line:
//
//	installed	verified	Whisper large-v3-turbo	C:\...\model.gguf
type hexModelStatus struct {
	State  string
	Verify string
	Model  string
	Path   string
}

type hexTranscriptReply struct {
	Version int    `json:"version"`
	Status  string `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Text    string `json:"text"`
}

// Status checks the installed CLI and selected model without starting Hex,
// changing settings, or downloading anything. Results are cached briefly so
// reconnecting phones do not repeatedly spawn processes.
func (h *Hex) Status(ctx context.Context) Status {
	h.mu.Lock()
	if h.hasCached && time.Since(h.cachedAt) < statusCacheTTL {
		cached := h.cached
		h.mu.Unlock()
		return cached
	}
	h.mu.Unlock()

	status := h.detectStatus(ctx)

	h.mu.Lock()
	h.cached = status
	h.cachedAt = time.Now()
	h.hasCached = true
	h.mu.Unlock()
	return status
}

func (h *Hex) detectStatus(ctx context.Context) Status {
	unavailable := func(reason string) Status {
		return Status{Provider: hexProviderName, Available: false, Reason: reason}
	}
	path, err := h.lookPath("hex")
	if err != nil || path == "" {
		return unavailable(hexReasonMissing)
	}

	ctx, cancel := context.WithTimeout(ctx, defaultStatusTimeout)
	defer cancel()

	// `--version` identifies the installed app without needing the app running.
	versionOut, _, _, err := h.run(ctx, path, "--version")
	appVersion := ""
	if err == nil {
		appVersion = parseHexVersion(string(versionOut))
	}

	// `hex model status` queries the selected model's local files and runs
	// without the Hex app, so it is safe to call from a stopped engine. It
	// prints TSV; there is no JSON flag for this subcommand in Hex 3.9.1.
	out, stderr, code, err := h.run(ctx, path, "model", "status", "--language", hexTranscribeLang)
	if err != nil {
		return unavailable(hexReasonModelUnknown + " (" + processFailure(statusCode(code), stderr, err) + ")")
	}
	status, ok := parseHexModelStatus(string(out))
	if !ok {
		return unavailable(hexReasonModelUnknown + " (モデル状態の出力を解釈できませんでした)")
	}
	if status.State != "installed" {
		return unavailable(hexReasonModel)
	}
	if status.Verify != "verified" {
		return unavailable(hexReasonPreparing)
	}
	return Status{
		Provider:  hexProviderName,
		Available: true,
		Version:   appVersion,
		Reason:    "",
	}
}

// parseHexModelStatus parses the tab-separated single-line output of
// `hex model status`. It never includes the file path in user-facing reasons.
func parseHexModelStatus(out string) (hexModelStatus, bool) {
	line := strings.TrimSpace(out)
	if line == "" {
		return hexModelStatus{}, false
	}
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	fields := strings.Split(line, "\t")
	if len(fields) < 2 {
		return hexModelStatus{}, false
	}
	st := hexModelStatus{State: fields[0], Verify: fields[1]}
	if len(fields) > 2 {
		st.Model = fields[2]
	}
	if len(fields) > 3 {
		st.Path = fields[3]
	}
	return st, true
}

func statusCode(code int) string {
	if code < 0 {
		return "起動に失敗"
	}
	return fmt.Sprintf("終了コード %d", code)
}

func processFailure(code string, stderr []byte, err error) string {
	msg := strings.TrimSpace(string(stderr))
	if msg == "" && err != nil {
		msg = err.Error()
	}
	msg = truncateRunes(msg, maxStderrExcerptRunes)
	if msg == "" {
		return code
	}
	return code + ": " + msg
}

func parseHexVersion(out string) string {
	line := strings.TrimSpace(out)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	fields := strings.Fields(line)
	if len(fields) == 2 && strings.EqualFold(fields[0], "hex") {
		return fields[1]
	}
	return ""
}

// Transcribe runs the official CLI with an argument array (never a shell), a
// bounded timeout, and strict exit-code/JSON validation. The file name is the
// only path passed; audio content is never logged.
func (h *Hex) Transcribe(ctx context.Context, wavPath, language string) (string, error) {
	if strings.TrimSpace(wavPath) == "" {
		return "", errors.New("empty audio path")
	}
	path, err := h.lookPath("hex")
	if err != nil || path == "" {
		return "", errors.New("hex CLI not found")
	}
	if language == "" {
		language = hexTranscribeLang
	}
	if strings.ContainsAny(language, "\x00\r\n") {
		return "", errors.New("invalid language tag")
	}
	stdout, stderr, code, runErr := h.run(ctx, path, "transcribe", wavPath, "--language", language, "--json")
	if runErr != nil {
		// The JSON reply is still useful on failure (for example exit 4 for
		// no-speech and exit 1 for unsupported input).
		if reply, ok := parseHexTranscript(stdout); ok {
			switch {
			case reply.Status == "error" && reply.Code == "no-speech":
				return "", ErrNoSpeech
			case reply.Status == "error" && reply.Code == "unsupported":
				return "", fmt.Errorf("%w: %s", ErrUnsupportedAudio, truncateRunes(reply.Message, maxStderrExcerptRunes))
			}
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("hex transcribe timed out")
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return "", errors.New("hex transcribe was cancelled")
		}
		return "", fmt.Errorf("hex transcribe failed (%s)", processFailure(statusCode(code), stderr, runErr))
	}
	reply, ok := parseHexTranscript(stdout)
	if !ok {
		return "", errors.New("hex transcribe returned an invalid JSON reply")
	}
	if reply.Version != HexCLIJSONVersion {
		return "", fmt.Errorf("unsupported hex transcribe reply version %d", reply.Version)
	}
	if reply.Status == "error" {
		switch reply.Code {
		case "no-speech":
			return "", ErrNoSpeech
		case "unsupported":
			return "", fmt.Errorf("%w: %s", ErrUnsupportedAudio, truncateRunes(reply.Message, maxStderrExcerptRunes))
		default:
			return "", fmt.Errorf("hex transcribe error: %s", truncateRunes(reply.Code, maxStderrExcerptRunes))
		}
	}
	if reply.Status != "transcript" {
		return "", errors.New("hex transcribe returned an unexpected status")
	}
	text := strings.TrimSpace(reply.Text)
	if text == "" {
		return "", ErrNoSpeech
	}
	if !utf8.ValidString(text) {
		return "", errors.New("hex transcribe returned invalid UTF-8")
	}
	if utf8.RuneCountInString(text) > maxTranscriptRunes {
		return "", fmt.Errorf("hex transcription is longer than %d characters", maxTranscriptRunes)
	}
	return text, nil
}

func parseHexTranscript(out []byte) (hexTranscriptReply, bool) {
	var reply hexTranscriptReply
	if len(bytes.TrimSpace(out)) == 0 {
		return reply, false
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return reply, false
	}
	if reply.Version == 0 || reply.Status == "" {
		return reply, false
	}
	return reply, true
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}
