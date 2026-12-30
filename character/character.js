// VRM のキャラを 1 体、canvas に描いて動かす。スマホの画面と編集画面のプレビューの両方で使う。
// `npm run build` で three.js ごと static/character.js にまとめる。

import * as THREE from "three";
import { GLTFLoader } from "three/addons/loaders/GLTFLoader.js";
import { VRMLoaderPlugin, VRMUtils } from "@pixiv/three-vrm";

const FPS = 30;           // つけっぱなしの画面なので、電池と発熱を抑える
const MAX_TEXTURE = 1024; // 4096px のテクスチャが何枚もあると、スマホのブラウザがメモリー不足で落ちる
const FOV = 25;
const BEAT = 2 * Math.PI * (110 / 60 / 2); // 曲に合わせた揺れ。曲のテンポはわからないので 110 BPM と決めておく

const REACTIONS = { ok: 1.1, ng: 2.2, wave: 2.6, hop: 1.0 }; // 反応の長さ（秒）

const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, v));
// 母音ごとの口の形（VRM の表情の名前）
const VOWELS = { a: "aa", i: "ih", u: "ou", e: "ee", o: "oh" };
const smooth = x => { x = clamp(x, 0, 1); return x * x * (3 - 2 * x); };
// 0 → 1 → 0。始まりと終わりをなめらかにする
const envelope = (t, len, edge = 0.3) => smooth(t / edge) * smooth((len - t) / edge);

export function createCharacter({ url, headers = {}, view = "" }) {
  const canvas = document.createElement("canvas");
  canvas.className = "character";
  const abort = new AbortController();
  const scene = new THREE.Scene();
  const camera = new THREE.PerspectiveCamera(FOV, 1, 0.05, 50);
  const light = new THREE.DirectionalLight(0xffffff, Math.PI * 0.8);
  light.position.set(0.5, 1, 1.5);
  const lookTarget = new THREE.Object3D();
  scene.add(light, new THREE.AmbientLight(0xffffff, Math.PI * 0.25), lookTarget);

  let renderer = null, vrm = null, bounds = null, disposed = false;
  let frame = 0, last = 0, time = 0;
  let mood = {};
  let reaction = null;                              // { type, t }
  const level = { dance: 0, sing: 0, live: 0 };     // 0〜1。状態が変わったときに少しずつ切り替える
  const gaze = { x: 0, y: 0, toX: 0, toY: 0, until: 0 };
  let blinkAt = 2;
  let talk = null;                                  // { track, clock }
  const mouth = { a: 0, i: 0, u: 0, e: 0, o: 0 };

  const ready = load();
  ready.catch(() => {}); // 呼び出し側が見ていなくても「未処理のエラー」にしない

  async function load() {
    const res = await fetch(url, { headers, signal: abort.signal });
    if (!res.ok) throw new Error(res.status === 404 ? "モデルのファイルがありません" : `モデルを読み込めません (${res.status})`);
    const data = await res.arrayBuffer();
    const loader = new GLTFLoader();
    loader.register(parser => new VRMLoaderPlugin(parser));
    const gltf = await loader.parseAsync(data, "");
    if (disposed) { VRMUtils.deepDispose(gltf.scene); throw new Error("disposed"); }
    if (!gltf.userData.vrm) throw new Error("VRM として読み込めません");
    await shrinkTextures(gltf.parser);
    VRMUtils.removeUnnecessaryVertices(gltf.scene);
    VRMUtils.combineSkeletons(gltf.scene);

    renderer = new THREE.WebGLRenderer({ canvas, alpha: true, antialias: true, powerPreference: "low-power" });
    renderer.setPixelRatio(Math.min(devicePixelRatio, 2));
    vrm = gltf.userData.vrm;
    VRMUtils.rotateVRM0(vrm); // 0.x は後ろを向いているので、1.0 に合わせて手前を向かせる
    vrm.scene.traverse(o => { o.frustumCulled = false; });
    if (vrm.lookAt) vrm.lookAt.target = lookTarget;
    scene.add(vrm.scene);
    pose(0);
    vrm.update(0);
    measure();
    resize();
    return { name: vrm.meta?.name || vrm.meta?.title || "", author: vrm.meta?.authors?.join("、") || vrm.meta?.author || "" };
  }

  async function shrinkTextures(parser) {
    const textures = await parser.getDependencies("texture");
    for (const src of new Set(textures.filter(Boolean).map(t => t.source))) {
      const img = src.data;
      const k = MAX_TEXTURE / Math.max(img?.width || 0, img?.height || 0);
      if (!(k < 1)) continue;
      const c = document.createElement("canvas");
      c.width = Math.max(1, Math.round(img.width * k));
      c.height = Math.max(1, Math.round(img.height * k));
      c.getContext("2d").drawImage(img, 0, 0, c.width, c.height);
      img.close?.();
      src.data = c;
      src.needsUpdate = true;
    }
  }

  // ---- 写す範囲 ----
  function measure() {
    vrm.scene.updateMatrixWorld(true);
    const y = name => vrm.humanoid.getNormalizedBoneNode(name)?.getWorldPosition(new THREE.Vector3()).y;
    const box = new THREE.Box3().setFromObject(vrm.scene);
    const head = y("head");
    const tall = head - box.min.y;
    // 大きな羽や帽子があっても、顔が小さくなりすぎないようにする
    bounds = { tall, head, feet: box.min.y, hips: y("hips"), neck: y("neck") ?? head - tall * 0.06,
      top: clamp(box.max.y, head + tall * 0.1, head + tall * 0.4) };
  }

  function resize() {
    const w = canvas.clientWidth, h = canvas.clientHeight;
    if (!renderer || !w || !h) return;
    renderer.setSize(w, h, false);
    const { tall, head, feet, hips, neck, top } = bounds;
    const bottom = view === "full" ? feet : view === "face" ? neck - tall * 0.04 : hips;
    const wide = tall * (view === "face" ? 0.25 : 0.5);
    const high = (top - bottom) * 1.08;
    const t = Math.tan(THREE.MathUtils.degToRad(FOV / 2));
    camera.aspect = w / h;
    camera.position.set(0, (top + bottom) / 2, Math.max(high / 2 / t, wide / 2 / t / camera.aspect) + tall * 0.08);
    camera.updateProjectionMatrix();
    camera.updateMatrixWorld();
    bounds.headAt = 0.5 - new THREE.Vector3(0, head + tall * 0.05, 0).project(camera).y / 2; // 顔が上から何割の所にあるか
    draw();
  }

  // ---- 動き ----
  // 角度は VRM 1.0 の向きで書く。0.x は体の向きが逆なので x と z を反転する
  function rotate(name, x, y, z, order = "XYZ") {
    const bone = vrm.humanoid.getNormalizedBoneNode(name);
    const s = vrm.meta?.metaVersion === "0" ? -1 : 1;
    bone?.rotation.set(x * s, y, z * s, order);
  }

  function pose(dt) {
    time += dt;
    const toward = (key, on) => { level[key] += ((on ? 1 : 0) - level[key]) * Math.min(1, dt * 3); };
    toward("dance", mood.playing);
    toward("sing", mood.playing && !mood.muted); // ミュート中は口を閉じる
    toward("live", mood.live);

    const w = { ok: 0, ng: 0, wave: 0, hop: 0 };
    let rt = 0;
    if (reaction) {
      reaction.t += dt;
      rt = reaction.t;
      const len = REACTIONS[reaction.type];
      if (rt >= len) reaction = null;
      else w[reaction.type] = envelope(rt, len);
    }

    // 視線。何もしていないときは、たまによそ見をして正面に戻る。配信中はカメラ目線のまま
    if (time > gaze.until) {
      const away = !mood.live && Math.hypot(gaze.toX, gaze.toY) < 0.01 && Math.random() < 0.5;
      gaze.toX = away ? (Math.random() - 0.5) * 1.2 : 0;
      gaze.toY = away ? (Math.random() - 0.5) * 0.4 : 0;
      gaze.until = time + (away ? 1 + Math.random() : 2 + Math.random() * 4);
    }
    const g = Math.min(1, dt * 8);
    gaze.x += (gaze.toX - gaze.x) * g;
    gaze.y += (gaze.toY - gaze.y) * g;
    if (bounds) lookTarget.position.set(gaze.x * 2, bounds.head + bounds.tall * 0.05 + gaze.y * 2, 2);
    const yaw = Math.atan(gaze.x) * 0.45, pitch = -Math.atan(gaze.y) * 0.35;

    const breath = Math.sin(time * 1.6);
    const sway = Math.sin(time * 0.7) * 0.015 * (1 - level.dance);
    const beat = Math.sin(time * BEAT) * level.dance;
    const bounce = Math.abs(Math.cos(time * BEAT)) * level.dance;
    const nod = w.ok * Math.max(0, Math.sin(rt * 11)) * 0.32;

    vrm.scene.position.y = (bounds?.tall || 1.4) * (w.hop * Math.abs(Math.sin(rt * 9)) * 0.035 - bounce * 0.004);
    rotate("hips", 0, beat * 0.06, sway + beat * 0.04);
    rotate("leftUpperLeg", 0, 0, -sway - beat * 0.04); // 腰を傾けても足は動かさない
    rotate("rightUpperLeg", 0, 0, -sway - beat * 0.04);
    rotate("spine", breath * 0.008 + w.ng * 0.1, yaw * 0.2, -sway - beat * 0.05);
    rotate("chest", breath * 0.012, yaw * 0.2, -beat * 0.03);
    rotate("neck", pitch * 0.4 + nod * 0.4 + w.ng * 0.12, yaw * 0.4, beat * 0.05);
    rotate("head", pitch * 0.6 + nod * 0.6 + w.ng * 0.22 + bounce * 0.05,
      yaw * 0.6 + w.ng * Math.sin(rt * 7) * 0.18, Math.sin(time * 0.5) * 0.02 + beat * 0.07 + w.wave * 0.1);

    // T ポーズから腕を下ろす。手を振るときは右腕だけ上げて、手のひらを前に向ける
    const arm = 1.22 + breath * 0.012 - level.dance * 0.12;
    rotate("leftUpperArm", 0, 0, -arm + beat * 0.05);
    rotate("rightUpperArm", 0, 0, arm + beat * 0.05 + w.wave * (0.55 - arm));
    rotate("leftLowerArm", 0, -0.12 - level.dance * 0.5, 0, "ZYX");
    rotate("rightLowerArm", -w.wave * 1.4, (0.12 + level.dance * 0.5) * (1 - w.wave), w.wave * (-2.0 + Math.sin(rt * 10) * 0.3), "ZYX");

    // 表情。モデルにない表情は無視される
    const face = vrm.expressionManager;
    if (!face) return;
    if (time > blinkAt + 0.16) blinkAt = time + 1.5 + Math.random() * 4;
    const vowel = vowelNow();
    // 笑顔の口と重なると大きく開きすぎるので、話している間は控えめにする
    const happy = Math.max(w.ok * 0.7, w.wave * 0.8, w.hop, level.live * 0.25) * (talk ? 0.5 : 1);
    face.setValue("happy", happy);
    face.setValue("sad", w.ng);
    face.setValue("relaxed", level.dance * 0.5 * (1 - Math.max(happy, w.ng)));
    const hum = talk ? 0 : level.sing * 0.35 * Math.max(0, Math.sin(time * BEAT * 2) * Math.sin(time * 2.3));
    for (const v in VOWELS) {
      mouth[v] += ((v === vowel ? 0.85 : 0) - mouth[v]) * Math.min(1, dt * 22);
      face.setValue(VOWELS[v], v === "a" ? Math.max(mouth.a, hum) : mouth[v]);
    }
    // 笑顔で目を閉じるモデルが多いので、まばたきを重ねて目がめり込まないようにする
    face.setValue("blink", Math.max(0, 1 - Math.abs(time - blinkAt - 0.08) / 0.08) * (1 - Math.max(happy, w.ng)));
  }

  // 今の口の形（a i u e o か空）。時間割がないときは、それらしく動かす
  function vowelNow() {
    const t = talk?.clock();
    if (t == null) { talk = null; return ""; }
    if (!talk.track) return "aiueo "[Math.floor(Math.abs(Math.sin(Math.floor(t * 8) * 12.9898) * 43758.5) % 6)].trim();
    let v = "";
    for (const k of talk.track) { if (k.t > t) break; v = k.v; }
    return v;
  }

  // ---- 描画 ----
  function draw() { renderer.render(scene, camera); }

  function loop(now) {
    frame = requestAnimationFrame(loop);
    if (!vrm || !renderer) return;
    const dt = (now - last) / 1000;
    if (dt < 1 / FPS - 0.004) return;
    last = now;
    const step = Math.min(dt, 0.1); // しばらく止まっていたあとに、髪や服が暴れないようにする
    pose(step);
    vrm.update(step);
    draw();
  }

  // 画面に出ている間だけ動かす（ページを切り替えて外されると大きさが 0 になる。
  // 画面を閉じたときや別のアプリに移ったときは、ブラウザが requestAnimationFrame を止める）
  const observer = new ResizeObserver(() => {
    const visible = canvas.clientWidth > 0 && canvas.clientHeight > 0;
    if (visible) resize();
    if (visible && !frame) frame = requestAnimationFrame(loop);
    if (!visible && frame) { cancelAnimationFrame(frame); frame = 0; }
  });
  observer.observe(canvas);

  return {
    canvas,
    ready, // 読み込みが終わると { name, author } になる
    react(type) { if (REACTIONS[type]) reaction = { type, t: 0 }; },
    setMood(m) { mood = m || {}; },
    // 声に合わせて口を動かす。引数は voice.js の onStart と同じ
    speak(track, clock) { talk = { track, clock }; },
    setView(v) { view = v || ""; resize(); },
    // 画面の (x, y) の方を見る
    lookAt(x, y) {
      const r = canvas.getBoundingClientRect();
      if (!r.height || !bounds) return;
      gaze.toX = clamp((x - (r.left + r.width / 2)) / r.height, -1.2, 1.2);
      gaze.toY = clamp((r.top + r.height * bounds.headAt - y) / r.height, -0.8, 0.8);
      gaze.until = time + 1.8;
    },
    dispose() {
      disposed = true;
      abort.abort();
      observer.disconnect();
      cancelAnimationFrame(frame);
      if (vrm) VRMUtils.deepDispose(vrm.scene);
      renderer?.dispose();
      renderer?.forceContextLoss();
      vrm = renderer = null;
      canvas.remove();
    },
  };
}
