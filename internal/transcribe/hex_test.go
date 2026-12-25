package transcribe

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type call struct {
	name string
	args []string
}

type fakeRunner struct {
	calls    []call
	stdout   string
	stderr   string
	exitCode int
	err      error
	// onRun, when set, may override the reply for one call.
	onRun func(ctx context.Context, name string, args []string) (string, string, int, error)
}

func (f *fakeRunner) run(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	f.calls = append(f.calls, call{name: name, args: append([]string(nil), args...)})
	if f.onRun != nil {
		out, errOut, code, err := f.onRun(ctx, name, args)
		return []byte(out), []byte(errOut), code, err
	}
	return []byte(f.stdout), []byte(f.stderr), f.exitCode, f.err
}

func found(_ string) (string, error) { return `C:\hex\hex.com`, nil }
func missing(string) (string, error) { return "", errors.New("not found") }

const installedStatus = "installed\tverified\tWhisper large-v3-turbo\tC:\\models\\model.gguf\n"

func TestStatusReportsAvailable(t *testing.T) {
	r := &fakeRunner{onRun: func(_ context.Context, _ string, args []string) (string, string, int, error) {
		if len(args) > 0 && args[0] == "--version" {
			return "hex 3.9.1\n", "", 0, nil
		}
		return installedStatus, "", 0, nil
	}}
	h := NewHexWithRunner(found, r.run)
	st := h.Status(context.Background())
	if !st.Available || st.Provider != "hex" || st.Version != "3.9.1" || st.Reason != "" {
		t.Fatalf("status = %+v", st)
	}
	if len(r.calls) != 2 {
		t.Fatalf("calls = %+v", r.calls)
	}
	// model status is queried by argument array, never a shell string.
	if got := strings.Join(r.calls[1].args, " "); got != "model status --language ja" {
		t.Errorf("model status args = %q", got)
	}
	// Cached while fresh: a second Status spawns nothing new.
	if st := h.Status(context.Background()); !st.Available || len(r.calls) != 2 {
		t.Fatalf("cached status = %+v, calls = %d", st, len(r.calls))
	}
}

func TestStatusReportsMissing(t *testing.T) {
	r := &fakeRunner{}
	st := NewHexWithRunner(missing, r.run).Status(context.Background())
	if st.Available || st.Reason != hexReasonMissing {
		t.Fatalf("status = %+v", st)
	}
	if len(r.calls) != 0 {
		t.Fatalf("missing binary still ran commands: %+v", r.calls)
	}
}

func TestStatusReportsUnpreparedModel(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want string
	}{
		{"not installed", "not_installed\tunverified\tWhisper large-v3-turbo\t\n", hexReasonModel},
		{"preparing", "installed\tunverified\tWhisper large-v3-turbo\tC:\\m.gguf\n", hexReasonPreparing},
		{"unparseable", "garbage", hexReasonModelUnknown + " (モデル状態の出力を解釈できませんでした)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{onRun: func(_ context.Context, _ string, args []string) (string, string, int, error) {
				if args[0] == "--version" {
					return "hex 3.9.1\n", "", 0, nil
				}
				return tc.out, "", 0, nil
			}}
			st := NewHexWithRunner(found, r.run).Status(context.Background())
			if st.Available || st.Reason != tc.want {
				t.Fatalf("status = %+v, want reason %q", st, tc.want)
			}
		})
	}
}

func TestStatusReportsModelStatusFailure(t *testing.T) {
	r := &fakeRunner{onRun: func(_ context.Context, _ string, args []string) (string, string, int, error) {
		if args[0] == "--version" {
			return "hex 3.9.1\n", "", 0, nil
		}
		return "", "boom", 2, errors.New("exit status 2")
	}}
	st := NewHexWithRunner(found, r.run).Status(context.Background())
	if st.Available || !strings.HasPrefix(st.Reason, hexReasonModelUnknown) || !strings.Contains(st.Reason, "boom") {
		t.Fatalf("status = %+v", st)
	}
}

func TestStatusTimeout(t *testing.T) {
	r := &fakeRunner{onRun: func(ctx context.Context, _ string, _ []string) (string, string, int, error) {
		<-ctx.Done()
		return "", "", -1, ctx.Err()
	}}
	st := NewHexWithRunner(found, r.run).Status(context.Background())
	if st.Available || st.Reason != hexReasonMissing && !strings.HasPrefix(st.Reason, hexReasonModelUnknown) {
		t.Fatalf("status = %+v", st)
	}
}

func TestTranscribeRunsExpectedCommand(t *testing.T) {
	r := &fakeRunner{stdout: `{"version":6,"status":"transcript","text":"  こんにちは  "}`}
	h := NewHexWithRunner(found, r.run)
	wav := filepath.Join(t.TempDir(), "a.wav")
	got, err := h.Transcribe(context.Background(), wav, "")
	if err != nil {
		t.Fatal(err)
	}
	if got != "こんにちは" {
		t.Fatalf("text = %q", got)
	}
	if c := r.calls[0]; c.name != `C:\hex\hex.com` || strings.Join(c.args, "|") != "transcribe|"+wav+"|--language|ja|--json" {
		t.Fatalf("call = %+v", c)
	}
}

func TestTranscribeLanguageIsPassedAndValidated(t *testing.T) {
	r := &fakeRunner{stdout: `{"version":6,"status":"transcript","text":"hi"}`}
	h := NewHexWithRunner(found, r.run)
	if _, err := h.Transcribe(context.Background(), "a.wav", "en-US"); err != nil {
		t.Fatal(err)
	}
	if args := strings.Join(r.calls[0].args, "|"); !strings.Contains(args, "--language|en-US") {
		t.Fatalf("args = %q", args)
	}
	for _, bad := range []string{"ja\n", "ja\x00", "ja\r"} {
		if _, err := h.Transcribe(context.Background(), "a.wav", bad); err == nil {
			t.Errorf("language %q accepted", bad)
		}
	}
}

func TestTranscribeFailures(t *testing.T) {
	cases := []struct {
		name     string
		stdout   string
		stderr   string
		exitCode int
		err      error
		ctx      func() (context.Context, context.CancelFunc)
		wantErr  string
		wantIs   error
	}{
		{"no speech exit", `{"version":6,"status":"error","code":"no-speech","message":"none"}`, "", 4, errors.New("exit status 4"), nil, "", ErrNoSpeech},
		{"unsupported exit", `{"version":6,"status":"error","code":"unsupported","message":"bad file"}`, "", 1, errors.New("exit status 1"), nil, "bad file", ErrUnsupportedAudio},
		{"generic failure", "", "oops", 1, errors.New("exit status 1"), nil, "oops", nil},
		{"timed out", "", "", -1, errors.New("signal: killed"), func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			return ctx, cancel
		}, "hex transcribe timed out", nil},
		{"cancelled", "", "", -1, context.Canceled, func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, "hex transcribe was cancelled", nil},
		{"invalid json", "not json", "", 0, nil, nil, "invalid JSON reply", nil},
		{"unsupported schema", `{"version":5,"status":"transcript","text":"x"}`, "", 0, nil, nil, "unsupported hex transcribe reply version 5", nil},
		{"status error no speech", `{"version":6,"status":"error","code":"no-speech"}`, "", 0, nil, nil, "", ErrNoSpeech},
		{"status error other", `{"version":6,"status":"error","code":"boom"}`, "", 0, nil, nil, "boom", nil},
		{"unexpected status", `{"version":6,"status":"partial","text":"x"}`, "", 0, nil, nil, "unexpected status", nil},
		{"empty text", `{"version":6,"status":"transcript","text":"   "}`, "", 0, nil, nil, "", ErrNoSpeech},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{stdout: tc.stdout, stderr: tc.stderr, exitCode: tc.exitCode, err: tc.err}
			ctx := context.Background()
			if tc.ctx != nil {
				var cancel context.CancelFunc
				ctx, cancel = tc.ctx()
				defer cancel()
			}
			_, err := NewHexWithRunner(found, r.run).Transcribe(ctx, "a.wav", "ja")
			if err == nil {
				t.Fatal("Transcribe succeeded")
			}
			if tc.wantIs != nil {
				if !errors.Is(err, tc.wantIs) {
					t.Fatalf("err = %v, want %v", err, tc.wantIs)
				}
				return
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestTranscribeTooLongAndMissingCLI(t *testing.T) {
	long := strings.Repeat("あ", maxTranscriptRunes+1)
	r := &fakeRunner{stdout: `{"version":6,"status":"transcript","text":"` + long + `"}`}
	if _, err := NewHexWithRunner(found, r.run).Transcribe(context.Background(), "a.wav", "ja"); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewHexWithRunner(missing, r.run).Transcribe(context.Background(), "a.wav", "ja"); err == nil {
		t.Fatal("missing CLI accepted")
	}
}

func TestParseHexVersion(t *testing.T) {
	if got := parseHexVersion("hex 3.9.1\n"); got != "3.9.1" {
		t.Fatalf("version = %q", got)
	}
	if got := parseHexVersion("Hex 3.9.1"); got != "3.9.1" {
		t.Errorf("parseHexVersion(Hex) = %q", got)
	}
	for _, out := range []string{"", "3.9.1", "hex", "other 1.0", "hex\nextra 2"} {
		if got := parseHexVersion(out); got != "" {
			t.Errorf("parseHexVersion(%q) = %q, want empty", out, got)
		}
	}
}
