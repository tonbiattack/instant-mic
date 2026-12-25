package protocol

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeAuth(t *testing.T) {
	good := `{"type":"auth","protocol":1,"deviceId":"dev-1","token":"secret"}`
	auth, err := DecodeAuth([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if auth.DeviceID != "dev-1" || auth.Token != "secret" {
		t.Fatalf("auth = %+v", auth)
	}

	bad := []string{
		`{"type":"text","protocol":1,"deviceId":"dev-1","token":"x"}`,
		`{"type":"auth","protocol":2,"deviceId":"dev-1","token":"x"}`,
		`{"type":"auth","protocol":1,"token":"x"}`,
		`{"type":"auth","protocol":1,"deviceId":"dev-1"}`,
		`not json`,
	}
	for _, s := range bad {
		if _, err := DecodeAuth([]byte(s)); err == nil {
			t.Errorf("DecodeAuth(%q) succeeded", s)
		}
	}
}

func TestDecodeText(t *testing.T) {
	msg, err := DecodeText([]byte(`{"type":"text","id":"op-1","text":"こんにちは"}`))
	if err != nil {
		t.Fatal(err)
	}
	if msg.ID != "op-1" || msg.Text != "こんにちは" {
		t.Fatalf("msg = %+v", msg)
	}

	bad := []string{
		`{"type":"key","id":"op-1","text":"x"}`,
		`{"type":"text","text":"x"}`,
		`{"type":"text","id":"bad id!","text":"x"}`,
		`{"type":"text","id":"op-1","text":""}`,
	}
	for _, s := range bad {
		if _, err := DecodeText([]byte(s)); err == nil {
			t.Errorf("DecodeText(%q) succeeded", s)
		}
	}
}

func TestDecodeKey(t *testing.T) {
	msg, err := DecodeKey([]byte(`{"type":"key","id":"op-1","key":"enter"}`))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Key != "enter" {
		t.Fatalf("msg = %+v", msg)
	}
	if _, err := DecodeKey([]byte(`{"type":"text","id":"op-1","key":"enter"}`)); err == nil {
		t.Fatal("wrong type accepted")
	}
	// A repeat count outside 1-5 is rejected before any injection happens.
	for _, s := range []string{
		`{"type":"key","id":"op-1","key":"backspace","count":6}`,
		`{"type":"key","id":"op-1","key":"backspace","count":-1}`,
	} {
		if _, err := DecodeKey([]byte(s)); err == nil {
			t.Errorf("DecodeKey(%q) succeeded", s)
		}
	}
}

func TestDecodeErase(t *testing.T) {
	good := `{"type":"erase","id":"op-1","count":5}`
	msg, err := DecodeErase([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Count != 5 {
		t.Fatalf("count = %d", msg.Count)
	}

	bad := []string{
		`{"type":"text","id":"op-1","count":5}`,
		`{"type":"erase","count":5}`,
		`{"type":"erase","id":"op-1"}`,
		`{"type":"erase","id":"op-1","count":0}`,
		`{"type":"erase","id":"op-1","count":-3}`,
		`{"type":"erase","id":"op-1","count":4001}`,
		`{"type":"erase","id":"bad id","count":1}`,
	}
	for _, s := range bad {
		if _, err := DecodeErase([]byte(s)); err == nil {
			t.Errorf("DecodeErase(%q) succeeded", s)
		}
	}
}

func TestValidID(t *testing.T) {
	for _, id := range []string{"op-1", "ABC_123", "", "bad id", strings.Repeat("a", 65)} {
		want := id != "" && !strings.ContainsAny(id, " ") && len(id) <= 64
		if got := ValidID(id); got != want {
			t.Errorf("ValidID(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestDecodeTranscribe(t *testing.T) {
	msg, err := DecodeTranscribe([]byte(`{"type":"transcribe","id":"op-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Language != "ja" {
		t.Fatalf("default language = %q", msg.Language)
	}
	msg, err = DecodeTranscribe([]byte(`{"type":"transcribe","id":"op-1","language":"en-US"}`))
	if err != nil || msg.Language != "en-US" {
		t.Fatalf("msg = %+v, err = %v", msg, err)
	}
	for _, s := range []string{
		`{"type":"audio","id":"op-1"}`,
		`{"type":"transcribe"}`,
		`{"type":"transcribe","id":"bad id"}`,
		`{"type":"transcribe","id":"op-1","language":"ja;rm -rf"}`,
		`{"type":"transcribe","id":"op-1","language":"japanese"}`,
		`not json`,
	} {
		if _, err := DecodeTranscribe([]byte(s)); err == nil {
			t.Errorf("DecodeTranscribe(%q) succeeded", s)
		}
	}
}

func TestDecodeAudio(t *testing.T) {
	pcm := []byte{1, 2, 3, 4}
	payload := base64.StdEncoding.EncodeToString(pcm)
	good := `{"type":"audio","id":"op-1","transcribeId":"tr-1",` +
		`"sampleRate":16000,"channels":1,"bits":16,"data":"` + payload + `"}`
	msg, err := DecodeAudio([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if string(msg.PCM) != string(pcm) {
		t.Fatalf("pcm = %v", msg.PCM)
	}

	// A recording longer than the 30 second cap is refused.
	tooLong := base64.StdEncoding.EncodeToString(make([]byte, MaxAudioBytes+2))
	bad := []string{
		`{"type":"transcribe","id":"op-1","transcribeId":"tr-1","sampleRate":16000,"channels":1,"bits":16,"data":"` + payload + `"}`,
		`{"type":"audio","id":"op-1","sampleRate":16000,"channels":1,"bits":16,"data":"` + payload + `"}`,
		`{"type":"audio","id":"op-1","transcribeId":"tr-1","sampleRate":8000,"channels":1,"bits":16,"data":"` + payload + `"}`,
		`{"type":"audio","id":"op-1","transcribeId":"tr-1","sampleRate":16000,"channels":2,"bits":16,"data":"` + payload + `"}`,
		`{"type":"audio","id":"op-1","transcribeId":"tr-1","sampleRate":16000,"channels":1,"bits":8,"data":"` + payload + `"}`,
		`{"type":"audio","id":"op-1","transcribeId":"tr-1","sampleRate":16000,"channels":1,"bits":16,"data":""}`,
		`{"type":"audio","id":"op-1","transcribeId":"tr-1","sampleRate":16000,"channels":1,"bits":16,"data":"!!!"}`,
		`{"type":"audio","id":"op-1","transcribeId":"tr-1","sampleRate":16000,"channels":1,"bits":16,"data":"` + base64.StdEncoding.EncodeToString([]byte{1, 2, 3}) + `"}`,
		`{"type":"audio","id":"op-1","transcribeId":"tr-1","sampleRate":16000,"channels":1,"bits":16,"data":"` + tooLong + `"}`,
		`not json`,
	}
	for _, s := range bad {
		if _, err := DecodeAudio([]byte(s)); err == nil {
			t.Errorf("DecodeAudio(%.80s) succeeded", s)
		}
	}
}

func TestDecodeTranscribeCancel(t *testing.T) {
	if _, err := DecodeTranscribeCancel([]byte(`{"type":"transcribeCancel","id":"op-1","transcribeId":"tr-1"}`)); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`{"type":"audio","id":"op-1","transcribeId":"tr-1"}`,
		`{"type":"transcribeCancel","id":"op-1"}`,
		`{"type":"transcribeCancel","transcribeId":"tr-1"}`,
	} {
		if _, err := DecodeTranscribeCancel([]byte(s)); err == nil {
			t.Errorf("DecodeTranscribeCancel(%q) succeeded", s)
		}
	}
}

func TestAckAndReadyJSONShape(t *testing.T) {
	ready := Ready{Type: TypeReady, Transcriber: TranscriberStatus{Provider: "hex", Available: true, Version: "3.9.1"}}
	data, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"transcriber":{"provider":"hex","available":true,"version":"3.9.1"}`) {
		t.Errorf("ready JSON = %s", data)
	}

	ack := Ack{Type: TypeAck, ID: "op-1", OK: true, Transcript: "こんにちは", TargetChanged: true, TargetToken: "tok"}
	data, err = json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"transcript":"こんにちは"`, `"targetChanged":true`, `"targetToken":"tok"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("ack JSON %s missing %s", data, want)
		}
	}
	// targetToken on an input message survives a round trip.
	var msg Text
	if err := json.Unmarshal([]byte(`{"type":"text","id":"op-1","text":"x","targetToken":"tok"}`), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.TargetToken != "tok" {
		t.Errorf("TargetToken = %q", msg.TargetToken)
	}
}

func TestAckJSONShape(t *testing.T) {
	ack := Ack{Type: TypeAck, ID: "op-1", OK: true, Applied: "enter"}
	data, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"type":"ack"`, `"id":"op-1"`, `"ok":true`, `"applied":"enter"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("ack JSON %s missing %s", data, want)
		}
	}
	// Empty optional fields should stay out of the payload.
	if strings.Contains(string(data), "duplicate") {
		t.Errorf("ack JSON includes duplicate=false: %s", data)
	}
}
