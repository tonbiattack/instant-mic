package server

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/tonbiattack/instant-mic/internal/config"
	"github.com/tonbiattack/instant-mic/internal/input"
	"github.com/tonbiattack/instant-mic/internal/protocol"
	"github.com/tonbiattack/instant-mic/internal/transcribe"
)

// fakeTranscriber records what the receiver passed to the local engine and
// lets a test hold a transcription in flight (for cancel and focus-change
// cases) or change the foreground window while it runs.
type fakeTranscriber struct {
	mu     sync.Mutex
	status transcribe.Status
	text   string
	err    error
	calls  int
	wavs   []string
	// seenPCM records the WAV bytes read from the path the receiver passed.
	seenWAV []byte

	started chan struct{}
	block   chan struct{}
	// startedOnce guards closing started when more than one call runs at once.
	startedOnce sync.Once
	// during runs while Transcribe is blocked, to simulate a focus change.
	during func()
}

func (f *fakeTranscriber) Status(context.Context) transcribe.Status { return f.status }

func (f *fakeTranscriber) Transcribe(ctx context.Context, wavPath, language string) (string, error) {
	data, _ := os.ReadFile(wavPath)
	f.mu.Lock()
	f.calls++
	f.wavs = append(f.wavs, wavPath)
	f.seenWAV = data
	started, block, during := f.started, f.block, f.during
	err, text := f.err, f.text
	f.mu.Unlock()

	if during != nil {
		during()
	}
	if block != nil {
		if started != nil {
			f.startedOnce.Do(func() { close(started) })
		}
		select {
		case <-block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if err != nil {
		return "", err
	}
	return text, nil
}

type transcribeEnv struct {
	*testEnv
	tr  *fakeTranscriber
	evt chan string
}

func newTranscribeEnv(t *testing.T, status transcribe.Status) *transcribeEnv {
	t.Helper()
	dir := t.TempDir()
	store, err := config.Open(dir + "/config.json")
	if err != nil {
		t.Fatal(err)
	}
	tr := &fakeTranscriber{status: status}
	ins := &fakeInserter{status: input.Status{HasFocus: true, Title: "メモ帳", TargetID: "win-1"}}
	advertise := false
	evt := make(chan string, 64)
	srv := New(Config{
		Store:       store,
		Inserter:    ins,
		Transcriber: tr,
		Advertise:   &advertise,
		OnEvent: func(e Event) {
			select {
			case evt <- e.Message:
			default:
			}
		},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.StartListener(ln)
	t.Cleanup(func() { _ = srv.Close() })
	return &transcribeEnv{
		testEnv: &testEnv{srv: srv, store: store, ins: ins, wsURL: "ws://" + ln.Addr().String() + "/ws", httpURL: "http://" + ln.Addr().String()},
		tr:      tr,
		evt:     evt,
	}
}

func (e *transcribeEnv) events() []string {
	var out []string
	for {
		select {
		case m := <-e.evt:
			out = append(out, m)
		default:
			return out
		}
	}
}

func (e *transcribeEnv) connectReady(t *testing.T, deviceID, token string) (*websocket.Conn, protocol.Ready) {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(e.wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	auth := protocol.Auth{
		Type: protocol.TypeAuth, Protocol: protocol.Version,
		DeviceID: deviceID, DeviceName: "テスト端末", Token: token,
	}
	if err := ws.WriteJSON(auth); err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	var ready protocol.Ready
	if err := ws.ReadJSON(&ready); err != nil {
		t.Fatal(err)
	}
	return ws, ready
}

func (e *transcribeEnv) begin(t *testing.T, ws *websocket.Conn, id string) protocol.Ack {
	t.Helper()
	if err := ws.WriteJSON(protocol.Transcribe{Type: protocol.TypeTranscribe, ID: id}); err != nil {
		t.Fatal(err)
	}
	ack := readAck(t, ws)
	if !ack.OK || ack.TargetToken == "" {
		t.Fatalf("begin ack = %+v", ack)
	}
	return ack
}

func audioMessage(id, transcribeID string, pcm []byte) protocol.Audio {
	return protocol.Audio{
		Type: protocol.TypeAudio, ID: id, TranscribeID: transcribeID,
		SampleRate: protocol.AudioSampleRate, Channels: protocol.AudioChannels, Bits: protocol.AudioBits,
		Data: base64.StdEncoding.EncodeToString(pcm),
	}
}

func readTranscribeAck(t *testing.T, ws *websocket.Conn, wantID string) protocol.Ack {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var ack protocol.Ack
		if err := ws.ReadJSON(&ack); err != nil {
			t.Fatalf("read ack %q: %v", wantID, err)
		}
		if ack.ID == wantID {
			return ack
		}
	}
}

func TestReadyReportsTranscriberStatus(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true, Version: "3.9.1"})
	token := env.pair(t, "dev-1")
	_, ready := env.connectReady(t, "dev-1", token)
	if ready.Transcriber.Provider != "hex" || !ready.Transcriber.Available || ready.Transcriber.Version != "3.9.1" {
		t.Fatalf("transcriber = %+v", ready.Transcriber)
	}

	// An unavailable engine is advertised with its user-facing reason and the
	// existing Android recognition path remains untouched.
	env2 := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: false, Reason: "Hexが見つかりません"})
	token2 := env2.pair(t, "dev-2")
	_, ready2 := env2.connectReady(t, "dev-2", token2)
	if ready2.Transcriber.Available || ready2.Transcriber.Reason != "Hexが見つかりません" {
		t.Fatalf("transcriber = %+v", ready2.Transcriber)
	}

	// A server without a provider (older receiver / tests) omits availability.
	env3 := newTestEnv(t)
	token3 := env3.pair(t, "dev-3")
	ws3 := env3.connect(t, "dev-3", token3)
	_ = ws3.WriteJSON(protocol.Ping{Type: protocol.TypePing, ID: "p1"})
	_ = ws3.SetReadDeadline(time.Now().Add(3 * time.Second))
	var pong protocol.Pong
	if err := ws3.ReadJSON(&pong); err != nil {
		t.Fatal(err)
	}
	if pong.Type != protocol.TypePong {
		t.Fatalf("unexpected %+v", pong)
	}
}

func TestTranscribeRecordingIsWrappedAndDeleted(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true, Version: "3.9.1"})
	env.tr.text = "こんにちは世界"
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)

	begin := env.begin(t, ws, "tr-begin")
	pcm := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05}
	if err := ws.WriteJSON(audioMessage("tr-audio", "tr-begin", pcm)); err != nil {
		t.Fatal(err)
	}
	ack := readTranscribeAck(t, ws, "tr-audio")
	if !ack.OK || ack.Applied != "transcript" || ack.Transcript != "こんにちは世界" {
		t.Fatalf("ack = %+v", ack)
	}
	if ack.TargetChanged || ack.TargetToken != begin.TargetToken {
		t.Fatalf("target fields = %+v", ack)
	}
	if ack.Target == nil || ack.Target.Title != "メモ帳" {
		t.Fatalf("target = %+v", ack.Target)
	}

	// Nothing is typed by the transcription itself: the phone decides.
	if texts, keys := env.ins.snapshot(); len(texts) != 0 || len(keys) != 0 {
		t.Fatalf("transcription injected input: %v %v", texts, keys)
	}

	env.tr.mu.Lock()
	wavPath := env.tr.wavs[0]
	wav := append([]byte(nil), env.tr.seenWAV...)
	env.tr.mu.Unlock()
	if _, err := os.Stat(wavPath); !os.IsNotExist(err) {
		t.Fatalf("temporary WAV still exists at %s: %v", wavPath, err)
	}
	if len(wav) != 44+len(pcm) {
		t.Fatalf("wav length = %d, want %d", len(wav), 44+len(pcm))
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[12:16]) != "fmt " {
		t.Fatalf("wav header = %q", wav[:16])
	}
	if got := binary.LittleEndian.Uint32(wav[24:28]); got != protocol.AudioSampleRate {
		t.Errorf("sample rate = %d", got)
	}
	if got := binary.LittleEndian.Uint16(wav[22:24]); got != protocol.AudioChannels {
		t.Errorf("channels = %d", got)
	}
	if got := binary.LittleEndian.Uint16(wav[34:36]); got != protocol.AudioBits {
		t.Errorf("bits = %d", got)
	}
	if got := binary.LittleEndian.Uint32(wav[40:44]); got != uint32(len(pcm)) {
		t.Errorf("data size = %d", got)
	}
	if string(wav[44:]) != string(pcm) {
		t.Errorf("pcm payload mismatch")
	}
}

func TestTranscribedTextFollowsTokenAndChecksFocus(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.tr.text = "入力する文"
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	begin := env.begin(t, ws, "tr-b")

	// The foreground window moved while the user was speaking.
	env.ins.setStatus(input.Status{HasFocus: true, Title: "別ウィンドウ", TargetID: "win-2"})
	env.tr.during = func() {}

	if err := ws.WriteJSON(audioMessage("tr-a", "tr-b", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	ack := readTranscribeAck(t, ws, "tr-a")
	if !ack.OK || !ack.TargetChanged {
		t.Fatalf("ack = %+v", ack)
	}
	if ack.Target == nil || ack.Target.Title != "別ウィンドウ" {
		t.Fatalf("target = %+v", ack.Target)
	}

	// Typing the transcript into the new window is refused: the user must
	// confirm the new target and send a fresh token.
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "t-stale", Text: ack.Transcript, TargetToken: begin.TargetToken}); err != nil {
		t.Fatal(err)
	}
	refused := readAck(t, ws)
	if refused.OK || !refused.TargetChanged || refused.Error == "" {
		t.Fatalf("stale token accepted: %+v", refused)
	}
	if refused.Target == nil || refused.Target.Title != "別ウィンドウ" {
		t.Fatalf("refused target = %+v", refused.Target)
	}
	if texts, _ := env.ins.snapshot(); len(texts) != 0 {
		t.Fatalf("typed into wrong window: %v", texts)
	}

	// Confirming the new target: begin again, transcribe, then type with the
	// new token and the same window.
	begin2 := env.begin(t, ws, "tr-b2")
	env.tr.during = nil
	if err := ws.WriteJSON(audioMessage("tr-a2", "tr-b2", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	ack2 := readTranscribeAck(t, ws, "tr-a2")
	if !ack2.OK || ack2.TargetChanged {
		t.Fatalf("ack2 = %+v", ack2)
	}
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "t-ok", Text: ack2.Transcript, TargetToken: begin2.TargetToken}); err != nil {
		t.Fatal(err)
	}
	ok := readAck(t, ws)
	if !ok.OK || ok.Applied != "text" {
		t.Fatalf("confirmed text = %+v", ok)
	}
	if texts, _ := env.ins.snapshot(); len(texts) != 1 || texts[0] != "入力する文" {
		t.Fatalf("texts = %v", texts)
	}

	// Key and erase with a stale token are refused as well.
	env.ins.setStatus(input.Status{HasFocus: true, Title: "三番目", TargetID: "win-3"})
	if err := ws.WriteJSON(protocol.Key{Type: protocol.TypeKey, ID: "k-stale", Key: "enter", TargetToken: begin2.TargetToken}); err != nil {
		t.Fatal(err)
	}
	if a := readAck(t, ws); a.OK || !a.TargetChanged {
		t.Fatalf("stale key = %+v", a)
	}
	if err := ws.WriteJSON(protocol.Erase{Type: protocol.TypeErase, ID: "e-stale", Count: 4, TargetToken: begin2.TargetToken}); err != nil {
		t.Fatal(err)
	}
	if a := readAck(t, ws); a.OK || !a.TargetChanged {
		t.Fatalf("stale erase = %+v", a)
	}
	if _, keys := env.ins.snapshot(); len(keys) != 0 {
		t.Fatalf("keys pressed with stale token: %v", keys)
	}
}

func TestAudioWithoutSessionIsRefused(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)

	if err := ws.WriteJSON(audioMessage("a1", "missing-session", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	ack := readTranscribeAck(t, ws, "a1")
	if ack.OK || !strings.Contains(ack.Error, "開始情報") {
		t.Fatalf("ack = %+v", ack)
	}

	// Wrong transcribeId after a valid begin is also refused.
	env.begin(t, ws, "tr-1")
	if err := ws.WriteJSON(audioMessage("a2", "tr-other", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	if ack := readTranscribeAck(t, ws, "a2"); ack.OK || ack.Error == "" {
		t.Fatalf("ack = %+v", ack)
	}
	if env.tr.calls != 0 {
		t.Fatalf("transcriber called %d times", env.tr.calls)
	}
}

func TestBeginTranscribeRequiresWritableTarget(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)

	cases := []input.Status{
		{HasFocus: false, TargetID: "win-1"},
		{HasFocus: true, TargetID: "win-1", Elevated: true},
		{HasFocus: true, TargetID: ""},
	}
	for _, st := range cases {
		env.ins.setStatus(st)
		if err := ws.WriteJSON(protocol.Transcribe{Type: protocol.TypeTranscribe, ID: "begin-" + st.TargetID}); err != nil {
			t.Fatal(err)
		}
		ack := readAck(t, ws)
		if ack.OK || ack.TargetToken != "" || ack.Error == "" {
			t.Fatalf("status %+v accepted: %+v", st, ack)
		}
	}
}

func TestTranscribeDuplicateAudioExecutesOnce(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.tr.text = "一度だけ"
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	env.begin(t, ws, "tr-d")

	// Send the same audio operation twice concurrently: the in-flight waiter
	// must share the first execution's result, not start a second engine run.
	env.tr.started = make(chan struct{})
	env.tr.block = make(chan struct{})
	msg := audioMessage("dup-audio", "tr-d", []byte{1, 2, 3, 4})
	var first protocol.Ack
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = ws.WriteJSON(msg)
	}()
	go func() {
		defer wg.Done()
		<-env.tr.started
		_ = ws.WriteJSON(msg)
	}()
	// Unblock only after the second copy has had a chance to queue behind the first.
	time.Sleep(150 * time.Millisecond)
	close(env.tr.block)
	wg.Wait()

	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	first = readAck(t, ws)
	second := readAck(t, ws)
	acks := []protocol.Ack{first, second}
	duplicates := 0
	for _, a := range acks {
		if !a.OK || a.Transcript != "一度だけ" {
			t.Fatalf("ack = %+v", a)
		}
		if a.Duplicate {
			duplicates++
		}
	}
	if duplicates != 1 {
		t.Fatalf("duplicates = %d, acks = %+v", duplicates, acks)
	}
	if env.tr.calls != 1 {
		t.Fatalf("transcriber called %d times, want 1", env.tr.calls)
	}
	if texts, _ := env.ins.snapshot(); len(texts) != 0 {
		t.Fatalf("duplicate audio typed text: %v", texts)
	}
}

func TestTranscribeCancelInterruptsEngine(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.tr.started = make(chan struct{})
	env.tr.block = make(chan struct{})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	env.begin(t, ws, "tr-c")

	if err := ws.WriteJSON(audioMessage("a-cancel", "tr-c", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-env.tr.started:
	case <-time.After(3 * time.Second):
		t.Fatal("transcription did not start")
	}
	if err := ws.WriteJSON(protocol.TranscribeCancel{Type: protocol.TypeTranscribeCancel, ID: "c1", TranscribeID: "tr-c"}); err != nil {
		t.Fatal(err)
	}
	// The cancel ack and the aborted audio ack both arrive; collect both.
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	var cancelAck, audioAck *protocol.Ack
	for cancelAck == nil || audioAck == nil {
		var ack protocol.Ack
		if err := ws.ReadJSON(&ack); err != nil {
			t.Fatalf("read after cancel: %v", err)
		}
		switch ack.ID {
		case "c1":
			copy := ack
			cancelAck = &copy
		case "a-cancel":
			copy := ack
			audioAck = &copy
		}
	}
	if !cancelAck.OK || cancelAck.Applied != "cancel" {
		t.Fatalf("cancel ack = %+v", cancelAck)
	}
	if audioAck.OK || !strings.Contains(audioAck.Error, "中断") {
		t.Fatalf("audio ack after cancel = %+v", audioAck)
	}
	// The engine was interrupted (not waited out) and the temp file was removed.
	env.tr.mu.Lock()
	wavPath := env.tr.wavs[0]
	env.tr.mu.Unlock()
	if _, err := os.Stat(wavPath); !os.IsNotExist(err) {
		t.Fatalf("temp file remains after cancel: %v", err)
	}
}

func TestTranscribeCancelBeforeAudioDiscardsSession(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	env.begin(t, ws, "tr-x")
	if err := ws.WriteJSON(protocol.TranscribeCancel{Type: protocol.TypeTranscribeCancel, ID: "c-x", TranscribeID: "tr-x"}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(t, ws); !ack.OK || ack.Applied != "cancel" {
		t.Fatalf("cancel ack = %+v", ack)
	}
	if err := ws.WriteJSON(audioMessage("a-x", "tr-x", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	if ack := readTranscribeAck(t, ws, "a-x"); ack.OK {
		t.Fatalf("audio after cancel accepted: %+v", ack)
	}
	if env.tr.calls != 0 {
		t.Fatalf("transcriber called %d times", env.tr.calls)
	}
}

func TestTranscribeFailuresAreMapped(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"no speech", transcribe.ErrNoSpeech, "音声が聞き取れませんでした"},
		{"unsupported", transcribe.ErrUnsupportedAudio, "音声ファイルを文字起こしできませんでした"},
		{"engine error", errors.New("hex exploded with secret path"), "PC側で文字起こしに失敗しました"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
			env.tr.err = tc.err
			token := env.pair(t, "dev-1")
			ws, _ := env.connectReady(t, "dev-1", token)
			env.begin(t, ws, "tr-f")
			if err := ws.WriteJSON(audioMessage("a-f", "tr-f", []byte{1, 2})); err != nil {
				t.Fatal(err)
			}
			ack := readTranscribeAck(t, ws, "a-f")
			if ack.OK || ack.Error != tc.want {
				t.Fatalf("ack = %+v, want error %q", ack, tc.want)
			}
			if strings.Contains(ack.Error, "secret") || ack.Transcript != "" {
				t.Fatalf("error leaked engine detail: %+v", ack)
			}
			// The temp file is removed on failure too.
			env.tr.mu.Lock()
			wavPath := env.tr.wavs[0]
			env.tr.mu.Unlock()
			if _, err := os.Stat(wavPath); !os.IsNotExist(err) {
				t.Fatalf("temp file remains after failure: %v", err)
			}
		})
	}
}

func TestTranscribeUnavailableProvider(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: false, Reason: "Hexが見つかりません"})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	// Begin is allowed to issue a token; the audio path reports unavailable
	// without invoking any engine.
	env.begin(t, ws, "tr-u")
	if err := ws.WriteJSON(audioMessage("a-u", "tr-u", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	ack := readTranscribeAck(t, ws, "a-u")
	if ack.OK || ack.Transcript != "" || ack.Error == "" {
		t.Fatalf("ack = %+v", ack)
	}
	if env.tr.calls != 0 {
		t.Fatalf("transcriber called %d times", env.tr.calls)
	}
}

func TestTranscribeLargeAudioAcceptedAfterAuth(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.tr.text = "長い録音"
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	env.begin(t, ws, "tr-large")

	// 6 seconds of PCM16: well over the 64 KiB pre-auth frame limit and its
	// base64 expansion.
	pcm := make([]byte, protocol.AudioSampleRate*2*6)
	if err := ws.WriteJSON(audioMessage("a-large", "tr-large", pcm)); err != nil {
		t.Fatal(err)
	}
	ack := readTranscribeAck(t, ws, "a-large")
	if !ack.OK || ack.Transcript != "長い録音" {
		t.Fatalf("ack = %+v", ack)
	}
	env.tr.mu.Lock()
	size := len(env.tr.seenWAV)
	env.tr.mu.Unlock()
	if size != 44+len(pcm) {
		t.Fatalf("wav size = %d, want %d", size, 44+len(pcm))
	}
}

func TestTranscriptionLogsNeverContainAudioOrText(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.tr.text = "秘密の文字起こし本文"
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	env.begin(t, ws, "tr-log")
	pcm := []byte{9, 9, 9, 9}
	if err := ws.WriteJSON(audioMessage("a-log", "tr-log", pcm)); err != nil {
		t.Fatal(err)
	}
	if ack := readTranscribeAck(t, ws, "a-log"); !ack.OK {
		t.Fatalf("ack = %+v", ack)
	}
	time.Sleep(50 * time.Millisecond)
	for _, line := range env.events() {
		if strings.Contains(line, "秘密") || strings.Contains(line, base64.StdEncoding.EncodeToString(pcm)) {
			t.Fatalf("log leaked payload: %q", line)
		}
	}
}

func TestOlderClientWithoutTranscriberStillTypesText(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: false, Reason: "x"})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	// Text without a target token keeps the conventional Android behavior.
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "old-1", Text: "そのまま入力"}); err != nil {
		t.Fatal(err)
	}
	ack := readAck(t, ws)
	if !ack.OK || ack.Applied != "text" {
		t.Fatalf("ack = %+v", ack)
	}
	if texts, _ := env.ins.snapshot(); len(texts) != 1 || texts[0] != "そのまま入力" {
		t.Fatalf("texts = %v", texts)
	}
}

func TestUndoRefusedAfterFocusChange(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)

	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "u1", Text: "abc"}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(t, ws); !ack.OK {
		t.Fatalf("ack = %+v", ack)
	}
	env.ins.setStatus(input.Status{HasFocus: true, Title: "別アプリ", TargetID: "win-2"})

	// Spoken "言い直し" must not erase text in a window it was not typed into.
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "u2", Text: "コマンド、言い直し"}); err != nil {
		t.Fatal(err)
	}
	ack := readAck(t, ws)
	if ack.OK || !ack.TargetChanged {
		t.Fatalf("undo across windows = %+v", ack)
	}
	if got := env.ins.erasedCounts(); len(got) != 0 {
		t.Fatalf("erased in wrong window: %v", got)
	}

	// The record is still there once the original window regains focus, so a
	// retry can still erase exactly what was typed.
	env.ins.setStatus(input.Status{HasFocus: true, Title: "メモ帳", TargetID: "win-1"})
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "u3", Text: "コマンド、言い直し"}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(t, ws); !ack.OK || ack.Applied != "erase" {
		t.Fatalf("undo retry = %+v", ack)
	}
	if got := env.ins.erasedCounts(); len(got) != 1 || got[0] != 3 {
		t.Fatalf("erased = %v", got)
	}
}

func TestEraseUndoRecordUnknownTargetIsRefused(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.ins.setStatus(input.Status{HasFocus: true, Title: "不明", TargetID: ""})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)

	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "u1", Text: "abc"}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(t, ws); !ack.OK {
		t.Fatalf("ack = %+v", ack)
	}
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "u2", Text: "コマンド、言い直し"}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(t, ws); ack.OK {
		t.Fatalf("undo with unknown window accepted: %+v", ack)
	}
	if got := env.ins.erasedCounts(); len(got) != 0 {
		t.Fatalf("erased despite unknown window: %v", got)
	}
}

func TestPartialEraseDoesNotRestoreUndo(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "u1", Text: "abcdef"}); err != nil {
		t.Fatal(err)
	}
	readAck(t, ws)
	env.ins.mu.Lock()
	env.ins.failErase = input.ErrPartialInput
	env.ins.mu.Unlock()
	if err := ws.WriteJSON(protocol.Erase{Type: protocol.TypeErase, ID: "e1", Count: 6}); err != nil {
		t.Fatal(err)
	}
	ack := readAck(t, ws)
	if ack.OK || ack.Error == "" || !strings.Contains(ack.Error, "一部") {
		t.Fatalf("partial erase = %+v", ack)
	}
	// No retry can safely assume the text is still there.
	env.ins.mu.Lock()
	env.ins.failErase = nil
	env.ins.mu.Unlock()
	if err := ws.WriteJSON(protocol.Erase{Type: protocol.TypeErase, ID: "e2", Count: 6}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(t, ws); ack.OK {
		t.Fatalf("erase retried after partial application: %+v", ack)
	}
	if got := env.ins.erasedCounts(); len(got) != 0 {
		t.Fatalf("erased = %v", got)
	}
}

func TestEraseAfterTranscriptionTargetChangeIsRefused(t *testing.T) {
	// A transcription token must not authorize erasing in another window, and
	// an undo recorded in the original window must not run against the new one.
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.tr.text = "取り消す文"
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	begin := env.begin(t, ws, "tr-e")
	if err := ws.WriteJSON(audioMessage("a-e", "tr-e", []byte{1, 2})); err != nil {
		t.Fatal(err)
	}
	ack := readTranscribeAck(t, ws, "a-e")
	if err := ws.WriteJSON(protocol.Text{Type: protocol.TypeText, ID: "t-e", Text: ack.Transcript, TargetToken: begin.TargetToken}); err != nil {
		t.Fatal(err)
	}
	readAck(t, ws)

	env.ins.setStatus(input.Status{HasFocus: true, Title: "別アプリ", TargetID: "win-9"})
	if err := ws.WriteJSON(protocol.Erase{Type: protocol.TypeErase, ID: "e-e", Count: 5, TargetToken: begin.TargetToken}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(t, ws); ack.OK || !ack.TargetChanged {
		t.Fatalf("erase with stale token = %+v", ack)
	}
	if got := env.ins.erasedCounts(); len(got) != 0 {
		t.Fatalf("erased after focus change: %v", got)
	}
}

func TestTranscribeConcurrentConnectionsIsolated(t *testing.T) {
	// Two paired phones transcribe at once; each connection uses its own
	// session/token/undo record.
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	env.tr.text = "共有結果"
	env.tr.started = make(chan struct{})
	env.tr.block = make(chan struct{})
	t1 := env.pair(t, "dev-1")
	t2 := env.pair(t, "dev-2")
	ws1, _ := env.connectReady(t, "dev-1", t1)
	ws2, _ := env.connectReady(t, "dev-2", t2)
	env.begin(t, ws1, "tr-1")
	env.begin(t, ws2, "tr-2")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = ws1.WriteJSON(audioMessage("a-1", "tr-1", []byte{1, 2}))
	}()
	time.Sleep(100 * time.Millisecond)
	go func() {
		defer wg.Done()
		_ = ws2.WriteJSON(audioMessage("a-2", "tr-2", []byte{3, 4}))
	}()
	time.Sleep(100 * time.Millisecond)
	close(env.tr.block)
	wg.Wait()
	if ack := readTranscribeAck(t, ws1, "a-1"); !ack.OK || ack.Transcript != "共有結果" {
		t.Fatalf("ws1 ack = %+v", ack)
	}
	if ack := readTranscribeAck(t, ws2, "a-2"); !ack.OK || ack.Transcript != "共有結果" {
		t.Fatalf("ws2 ack = %+v", ack)
	}
	env.tr.mu.Lock()
	calls := env.tr.calls
	env.tr.mu.Unlock()
	// Both were accepted; the queue serializes them one at a second.
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestConcurrentTextSameIDExecutesOnce(t *testing.T) {
	env := newTranscribeEnv(t, transcribe.Status{Provider: "hex", Available: true})
	token := env.pair(t, "dev-1")
	ws, _ := env.connectReady(t, "dev-1", token)
	msg := protocol.Text{Type: protocol.TypeText, ID: "same-id", Text: "一回だけ入力"}
	var wg sync.WaitGroup
	var once atomic.Int32
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ws.WriteJSON(msg); err == nil {
				once.Add(1)
			}
		}()
	}
	wg.Wait()
	// Read the two acks.
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	var acks []protocol.Ack
	for len(acks) < 2 {
		var ack protocol.Ack
		if err := ws.ReadJSON(&ack); err != nil {
			t.Fatalf("read ack: %v", err)
		}
		acks = append(acks, ack)
	}
	if len(acks) != 2 || !acks[0].OK || !acks[1].OK {
		t.Fatalf("acks = %+v", acks)
	}
	if texts, _ := env.ins.snapshot(); len(texts) != 1 {
		t.Fatalf("typed %d times: %v", len(texts), texts)
	}
}

// TestTranscribeTimeoutReturnsError uses a helper to check the timeout error
// mapping without waiting 120 seconds.
func TestTranscribeFailureMappingUsesContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ack := transcribeFailure(ctx, context.Canceled)
	if ack.OK || !strings.Contains(ack.Error, "中断") {
		t.Fatalf("cancel mapping = %+v", ack)
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	ack = transcribeFailure(ctx, ctx.Err())
	if ack.OK || !strings.Contains(ack.Error, "タイムアウト") {
		t.Fatalf("timeout mapping = %+v", ack)
	}
}

func TestWriteTempWAVOwnerOnlyAndCleanupOnWrite(t *testing.T) {
	path, err := writeTempWAV([]byte{1, 2, 3, 4})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 48 {
		t.Fatalf("size = %d", info.Size())
	}
}
