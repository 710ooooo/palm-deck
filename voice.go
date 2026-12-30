package main

// キャラやボタンのセリフ。PC で VOICEVOX が動いていれば、その声と口の動きをスマホに渡す。
// 動いていなければセリフの文字だけを返し、スマホの読み上げ機能で話す。VOICEVOX は配布物に入れない。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultVoicevoxURL = "http://127.0.0.1:50021"
	defaultSpeaker     = 3 // ずんだもん（ノーマル）
	maxLine            = 200
	maxAudio           = 20 << 20
	voiceCacheSize     = 50
)

type VoiceConfig struct {
	URL       string `json:"url,omitempty"`       // VOICEVOX の接続先。空ならこの PC
	Speaker   *int   `json:"speaker,omitempty"`   // 声（VOICEVOX のスタイル ID）。0 も正しい ID なのでポインターにする
	SpeakLive bool   `json:"speakLive,omitempty"` // OBS の配信・録画中も話す
}

func (v *VoiceConfig) url() string {
	if v == nil || strings.TrimSpace(v.URL) == "" {
		return defaultVoicevoxURL
	}
	return strings.TrimRight(strings.TrimSpace(v.URL), "/")
}

func (v *VoiceConfig) speaker() int {
	if v == nil || v.Speaker == nil {
		return defaultSpeaker
	}
	return *v.Speaker
}

func (v *VoiceConfig) validate() error {
	if v == nil {
		return nil
	}
	if u, err := url.Parse(v.url()); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("VOICEVOX の接続先は http://127.0.0.1:50021 のように書いてください")
	}
	return nil
}

// セリフは 1 行に 1 つ。何行かあれば、その中から選んで話す
func sayLines(say string) []string {
	var lines []string
	for _, l := range strings.Split(say, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

func validateSay(say string) error {
	for _, l := range sayLines(say) {
		if utf8.RuneCountInString(l) > maxLine {
			return fmt.Errorf("セリフは 1 行 %d 文字までにしてください", maxLine)
		}
	}
	return nil
}

// T 秒から先の口の形。V は a i u e o、口を閉じるときは空
type mouthKey struct {
	T float64 `json:"t"`
	V string  `json:"v"`
}

type speech struct {
	Text  string     `json:"text"`
	Audio []byte     `json:"audio,omitempty"` // WAV。空ならスマホの読み上げ機能で話す
	Mouth []mouthKey `json:"mouth,omitempty"`
	Quiet bool       `json:"quiet,omitempty"` // 配信・録画中なので話さない
}

type mora struct {
	ConsonantLength *float64 `json:"consonant_length"`
	Vowel           string   `json:"vowel"`
	VowelLength     float64  `json:"vowel_length"`
}

// VOICEVOX の audio_query の結果から、口の形の時間割を作る
func mouthTrack(query []byte) ([]mouthKey, error) {
	var q struct {
		AccentPhrases []struct {
			Moras     []mora `json:"moras"`
			PauseMora *mora  `json:"pause_mora"`
		} `json:"accent_phrases"`
		SpeedScale float64 `json:"speedScale"`
		Pre        float64 `json:"prePhonemeLength"`
	}
	if err := json.Unmarshal(query, &q); err != nil {
		return nil, err
	}
	if q.SpeedScale <= 0 {
		q.SpeedScale = 1
	}
	t := q.Pre
	keys := []mouthKey{{0, ""}}
	add := func(m mora) {
		if m.ConsonantLength != nil {
			t += *m.ConsonantLength
		}
		v := strings.ToLower(m.Vowel) // 大文字は無声化した母音
		if len(v) != 1 || !strings.Contains("aiueo", v) {
			v = "" // ん・っ・間
		}
		keys = append(keys, mouthKey{t / q.SpeedScale, v})
		t += m.VowelLength
	}
	for _, p := range q.AccentPhrases {
		for _, m := range p.Moras {
			add(m)
		}
		if p.PauseMora != nil {
			add(*p.PauseMora)
		}
	}
	return append(keys, mouthKey{t / q.SpeedScale, ""}), nil
}

type voicevox struct {
	client *http.Client
	mu     sync.Mutex
	cache  map[string]speech
	order  []string             // 古い順
	down   map[string]time.Time // つながらなかった接続先と、次に試す時刻
}

func newVoicevox() *voicevox {
	return &voicevox{
		client: &http.Client{
			Timeout: 20 * time.Second, // 初めての声は VOICEVOX が読み込むのに時間がかかる
			// 起動していないとき、Windows では断られるまで 2 秒ほどかかるので早めにあきらめる
			Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 700 * time.Millisecond}).DialContext},
		},
		cache: map[string]speech{}, down: map[string]time.Time{},
	}
}

func (vv *voicevox) call(ctx context.Context, method, u string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := vv.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAudio+1))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("VOICEVOX: %s", res.Status)
	}
	if len(b) > maxAudio {
		return nil, errors.New("VOICEVOX: 音声が長すぎます")
	}
	return b, nil
}

func (vv *voicevox) synth(ctx context.Context, v *VoiceConfig, text string) (speech, error) {
	base := v.url()
	key := fmt.Sprintf("%s\n%d\n%s", base, v.speaker(), text)
	vv.mu.Lock()
	sp, ok := vv.cache[key]
	down := time.Now().Before(vv.down[base])
	vv.mu.Unlock()
	if ok {
		return sp, nil
	}
	if down {
		return speech{}, errors.New("VOICEVOX につながりません")
	}

	q := url.Values{"text": {text}, "speaker": {fmt.Sprint(v.speaker())}}
	query, err := vv.call(ctx, "POST", base+"/audio_query?"+q.Encode(), nil)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			vv.mu.Lock()
			vv.down[base] = time.Now().Add(20 * time.Second) // ボタンを押すたびに待たせない
			vv.mu.Unlock()
		}
		return speech{}, err
	}
	mouth, err := mouthTrack(query)
	if err != nil {
		return speech{}, err
	}
	q.Del("text")
	wav, err := vv.call(ctx, "POST", base+"/synthesis?"+q.Encode(), query)
	if err != nil {
		return speech{}, err
	}
	sp = speech{Text: text, Audio: wav, Mouth: mouth}

	vv.mu.Lock()
	defer vv.mu.Unlock()
	if _, ok := vv.cache[key]; !ok {
		vv.order = append(vv.order, key)
	}
	vv.cache[key] = sp
	if len(vv.order) > voiceCacheSize {
		delete(vv.cache, vv.order[0])
		vv.order = vv.order[1:]
	}
	return sp, nil
}

type voiceStyle struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// 選べる声の一覧。「キャラ名（スタイル名）」にして返す
func (vv *voicevox) styles(ctx context.Context, v *VoiceConfig) ([]voiceStyle, error) {
	b, err := vv.call(ctx, "GET", v.url()+"/speakers", nil)
	if err != nil {
		return nil, err
	}
	var speakers []struct {
		Name   string `json:"name"`
		Styles []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"styles"`
	}
	if err := json.Unmarshal(b, &speakers); err != nil {
		return nil, errors.New("VOICEVOX の返事を読めません")
	}
	vv.mu.Lock()
	delete(vv.down, v.url()) // つながったので、すぐ使えるようにする
	vv.mu.Unlock()
	list := []voiceStyle{}
	for _, s := range speakers {
		for _, st := range s.Styles {
			if st.Type == "" || st.Type == "talk" { // 歌用の声は読み上げに使えない
				list = append(list, voiceStyle{st.ID, s.Name + "（" + st.Name + "）"})
			}
		}
	}
	return list, nil
}

// POST /api/speak/{id} … ボタンに登録したセリフを 1 つ話す。スマホから文章は受け取らない
func (s *server) handleSpeak(w http.ResponseWriter, r *http.Request) {
	c, err := s.loadConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var lines []string
	for _, b := range c.Buttons {
		if b.ID == r.PathValue("id") {
			lines = sayLines(b.Say)
			break
		}
	}
	if len(lines) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "セリフがありません"})
		return
	}
	text := lines[rand.IntN(len(lines))]

	// 声がマイクに入らないよう、配信・録画中は黙る。
	// 「配信」ボタンを押した直後にも効くよう、覚えておいた状態は使わない
	live := make(chan bool, 1)
	go func() {
		live <- (c.Voice == nil || !c.Voice.SpeakLive) &&
			(computeStatus(c, Button{Status: "obs.streaming"}).On || computeStatus(c, Button{Status: "obs.recording"}).On)
	}()
	sp, err := s.voice.synth(r.Context(), c.Voice, text)
	if err != nil {
		sp = speech{Text: text}
	}
	if <-live {
		sp = speech{Quiet: true}
	}
	log.Printf("%s speak %s -> voicevox=%v quiet=%v", r.RemoteAddr, r.PathValue("id"), sp.Audio != nil, sp.Quiet)
	writeJSON(w, http.StatusOK, sp)
}

// POST /api/edit/speak {"text", "voice"} … 編集画面で、保存する前に聞いてみる
func (s *server) handleEditSpeak(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text  string       `json:"text"`
		Voice *VoiceConfig `json:"voice"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	lines := sayLines(req.Text)
	if len(lines) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "セリフを入れてください"})
		return
	}
	if err := errors.Join(req.Voice.validate(), validateSay(req.Text)); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	text := lines[rand.IntN(len(lines))]
	sp, err := s.voice.synth(r.Context(), req.Voice, text)
	if err != nil {
		sp = speech{Text: text}
	}
	writeJSON(w, http.StatusOK, sp)
}

// POST /api/edit/voices {"url"} … VOICEVOX で選べる声の一覧
func (s *server) handleEditVoices(w http.ResponseWriter, r *http.Request) {
	var v VoiceConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if err := v.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	list, err := s.voice.styles(r.Context(), &v)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "VOICEVOX につながりません"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"styles": list, "default": defaultSpeaker})
}
