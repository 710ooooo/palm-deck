// セリフを鳴らす。PC から VOICEVOX の音声が届けばそれを、なければブラウザの読み上げ機能を使う。
// スマホの画面と編集画面の両方で使う

export function createVoice() {
  let ctx = null, source = null, primed = false, turn = 0;
  const synth = window.speechSynthesis;

  function stop() {
    turn++;
    try { source?.stop(); } catch {}
    source = null;
    if (synth?.speaking || synth?.pending) synth.cancel();
  }

  return {
    stop,

    // スマホのブラウザは、画面に触ったときの処理の中で一度鳴らさないと音を出せない。
    // 音声は PC から遅れて届くので、触るたびに先に準備しておく
    unlock() {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (AC) {
        ctx ||= new AC();
        if (ctx.state !== "running") ctx.resume().catch(() => {});
      }
      if (synth && !primed) {
        primed = true;
        const u = new SpeechSynthesisUtterance(" ");
        u.volume = 0;
        synth.speak(u);
      }
    },

    // speech: { text, audio, mouth }。話し始めたら onStart(口の形の時間割, 今の秒数を返す関数) を呼ぶ。
    // 話し終わると秒数の代わりに null を返す。読み上げ機能では時間割がわからないので null を渡す
    async play(speech, onStart) {
      stop();
      const my = turn;
      if (speech.audio && ctx) {
        const bytes = Uint8Array.from(atob(speech.audio), c => c.charCodeAt(0));
        const buffer = await ctx.decodeAudioData(bytes.buffer);
        if (my !== turn) return;
        source = ctx.createBufferSource();
        source.buffer = buffer;
        source.connect(ctx.destination);
        const start = ctx.currentTime;
        source.start();
        onStart?.(speech.mouth || null, () => {
          const t = ctx.currentTime - start;
          return my === turn && t < buffer.duration ? t : null;
        });
        return;
      }
      if (!synth) throw new Error("このブラウザは読み上げに対応していません");
      const u = new SpeechSynthesisUtterance(speech.text);
      u.lang = "ja-JP";
      const ja = synth.getVoices().find(v => v.lang.replace("_", "-").startsWith("ja"));
      if (ja) u.voice = ja;
      let done = false;
      u.onstart = () => {
        const start = performance.now();
        onStart?.(null, () => (my === turn && !done ? (performance.now() - start) / 1000 : null));
      };
      u.onend = u.onerror = () => { done = true; };
      synth.speak(u);
    },
  };
}
