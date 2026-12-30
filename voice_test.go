package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
)

const fakeQuery = `{"accent_phrases":[
 {"moras":[{"text":"カ","consonant":"k","consonant_length":0.1,"vowel":"a","vowel_length":0.2},
           {"text":"ス","consonant":"s","consonant_length":0.1,"vowel":"U","vowel_length":0.1}],
  "pause_mora":{"text":"、","consonant":null,"consonant_length":null,"vowel":"pau","vowel_length":0.3}},
 {"moras":[{"text":"ン","consonant":null,"consonant_length":null,"vowel":"N","vowel_length":0.1}],"pause_mora":null}],
 "speedScale":2.0,"prePhonemeLength":0.1,"postPhonemeLength":0.1}`

func TestMouthTrack(t *testing.T) {
	got, err := mouthTrack([]byte(fakeQuery))
	if err != nil {
		t.Fatal(err)
	}
	for i := range got { // 小数の誤差を落とす
		got[i].T = float64(int(got[i].T*1000+0.5)) / 1000
	}
	want := []mouthKey{{0, ""}, {0.1, "a"}, {0.25, "u"}, {0.3, ""}, {0.45, ""}, {0.5, ""}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func TestSpeak(t *testing.T) {
	var synths atomic.Int32
	vv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/audio_query":
			if r.Method != "POST" || r.FormValue("text") != "やあ" || r.FormValue("speaker") != "0" {
				w.WriteHeader(422)
				return
			}
			io.WriteString(w, fakeQuery)
		case "/synthesis":
			if b, _ := io.ReadAll(r.Body); string(b) != fakeQuery || r.URL.Query().Get("speaker") != "0" {
				w.WriteHeader(422)
				return
			}
			synths.Add(1)
			io.WriteString(w, "RIFFwav")
		case "/speakers":
			io.WriteString(w, `[{"name":"ずんだもん","styles":[{"name":"ノーマル","id":3,"type":"talk"},{"name":"歌","id":3003,"type":"sing"}]}]`)
		}
	}))
	defer vv.Close()

	obsURL, _ := fakeOBS(t, "pw") // 録画中と答える
	password := "違う"              // つながらないので、録画中とはわからない
	obs = &obsClient{}
	path := t.TempDir() + "/buttons.json"
	s := &server{configPath: path, token: "phone", voice: newVoicevox()}
	zero := 0
	speak := func(v *VoiceConfig, id string) (int, speech) {
		b, _ := json.Marshal(Config{Voice: v, OBS: &OBSConfig{URL: obsURL, Password: password},
			Buttons: []Button{{ID: "a", Say: "\n やあ \n"}, {ID: "none"}}})
		os.WriteFile(path, b, 0o644)
		r := httptest.NewRequest("POST", "/api/speak/"+id, nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.handleSpeak(w, r)
		var sp speech
		json.Unmarshal(w.Body.Bytes(), &sp)
		return w.Code, sp
	}

	for range 2 { // 2 回目は覚えておいた音声を使う
		if code, sp := speak(&VoiceConfig{URL: vv.URL, Speaker: &zero}, "a"); code != 200 || string(sp.Audio) != "RIFFwav" || sp.Text != "やあ" || len(sp.Mouth) == 0 {
			t.Errorf("VOICEVOX あり: %d %+v", code, sp)
		}
	}
	if n := synths.Load(); n != 1 {
		t.Errorf("音声合成が %d 回", n)
	}
	// 起動していない・その声がないときは、文字だけ返す
	for _, v := range []*VoiceConfig{{URL: "http://127.0.0.1:1"}, {URL: vv.URL}} {
		if code, sp := speak(v, "a"); code != 200 || sp.Text != "やあ" || sp.Audio != nil {
			t.Errorf("VOICEVOX なし: %d %+v", code, sp)
		}
	}
	if code, _ := speak(nil, "none"); code != 404 {
		t.Errorf("セリフのないボタン: %d", code)
	}
	password = "pw"
	obs = &obsClient{}
	if _, sp := speak(&VoiceConfig{URL: vv.URL, Speaker: &zero}, "a"); !sp.Quiet || sp.Text != "" || sp.Audio != nil {
		t.Errorf("録画中なのに話した: %+v", sp)
	}
	if _, sp := speak(&VoiceConfig{URL: vv.URL, Speaker: &zero, SpeakLive: true}, "a"); sp.Quiet || sp.Audio == nil {
		t.Errorf("録画中も話す設定: %+v", sp)
	}
	list, err := s.voice.styles(t.Context(), &VoiceConfig{URL: vv.URL + "/"})
	if err != nil || !reflect.DeepEqual(list, []voiceStyle{{3, "ずんだもん（ノーマル）"}}) {
		t.Errorf("声の一覧: %v %v", list, err)
	}
}
