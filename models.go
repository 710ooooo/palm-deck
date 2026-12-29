package main

// スマホの画面で動かすキャラの 3D モデル（VRM）。設定フォルダの models/ に「中身のハッシュ.vrm」の名前で保存する。
// モデルには作者ごとの利用条件があるので配布物には入れず、使う人が編集画面から自分のファイルを入れる。

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

const maxModelSize = 200 << 20

var (
	modelName  = regexp.MustCompile(`^[0-9a-f]{16}\.vrm$`)
	modelViews = map[string]bool{"": true, "full": true, "face": true}

	errNotVRM   = errors.New("VRM ファイル（.vrm）を選んでください")
	errModelBig = errors.New("モデルが大きすぎます（200MB まで）")
)

// VRM は glTF のバイナリ (GLB) に VRM の拡張を足したもの。先頭の JSON に拡張があるかを見る
func checkVRM(r io.Reader) error {
	var h struct {
		Magic, Version, Length, JSONLen, JSONType uint32
	}
	if err := binary.Read(r, binary.LittleEndian, &h); err != nil {
		return errNotVRM
	}
	if h.Magic != 0x46546C67 || h.JSONType != 0x4E4F534A || h.JSONLen > maxModelSize { // "glTF", "JSON"
		return errNotVRM
	}
	var g struct {
		Extensions map[string]json.RawMessage `json:"extensions"`
	}
	if err := json.NewDecoder(io.LimitReader(r, int64(h.JSONLen))).Decode(&g); err != nil {
		return errNotVRM
	}
	if g.Extensions["VRM"] == nil && g.Extensions["VRMC_vrm"] == nil { // 0.x と 1.0
		return errNotVRM
	}
	return nil
}

// 大きいファイルなので、メモリーに載せずに一時ファイルへ書きながらハッシュを取る
func (s *server) saveModel(r io.Reader) (string, error) {
	if err := os.MkdirAll(s.modelDir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(s.modelDir, "upload-*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name()) // うまくいったときは名前が変わっているので何も起きない
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, maxModelSize+1))
	if err != nil {
		return "", err
	}
	if n > maxModelSize {
		return "", errModelBig
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if err := checkVRM(f); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	name := hex.EncodeToString(h.Sum(nil)[:8]) + ".vrm"
	path := filepath.Join(s.modelDir, name)
	if _, err := os.Stat(path); err == nil {
		return name, nil // 同じモデルはもう入っている
	}
	return name, os.Rename(f.Name(), path)
}

// POST /api/edit/model … 編集画面で選んだ VRM ファイルをそのまま送る
func (s *server) handleModelUpload(w http.ResponseWriter, r *http.Request) {
	name, err := s.saveModel(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": name})
}

// GET /api/model/{name}。再配布できないモデルが多いので、画像と違ってトークンがないと渡さない
func (s *server) handleModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !modelName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "model/gltf-binary")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeFile(w, r, filepath.Join(s.modelDir, name))
}

// キャラの様子を決める PC の状態。調べられないもの（OBS が起動していない など）は false にする
type mood struct {
	Playing bool `json:"playing"` // Spotify が再生中
	Muted   bool `json:"muted"`   // スピーカーがミュート中
	Live    bool `json:"live"`    // OBS が配信中か録画中
}

// GET /api/mood … キャラを表示している間だけ呼ばれる。
// OBS につながらないときは時間がかかるので、ボタンの状態 (/api/status) を待たせないよう分けてある
func (s *server) handleMood(w http.ResponseWriter, r *http.Request) {
	c, err := s.loadConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	names := []string{"spotify.playing", "audio.muted", "obs.streaming", "obs.recording"}
	on := make([]bool, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			on[i] = buttonStatus(c, Button{Status: n}).On
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, mood{Playing: on[0], Muted: on[1], Live: on[2] || on[3]})
}
