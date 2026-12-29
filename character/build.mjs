// three.js と three-vrm を 1 つにまとめて static/ に置く。できたファイルもコミットするので、
// Palm Deck 自体のビルド (go build) に Node.js は要らない
import { build } from "esbuild";
import { readFileSync, writeFileSync } from "node:fs";

const out = new URL("../static/", import.meta.url).pathname;
const result = await build({
  entryPoints: ["character.js"], outfile: out + "character.js",
  bundle: true, minify: true, format: "esm", target: ["safari16.2", "chrome111"],
  legalComments: "none", metafile: true,
  banner: { js: "/* character/ から作ったファイル。直接書き換えない。ライセンス: character.LICENSE.txt */" },
});

// まとめたライブラリのライセンス文を集める
const packages = new Set(Object.keys(result.metafile.inputs)
  .map(p => p.match(/^node_modules\/((?:@[^/]+\/)?[^/]+)/)?.[1]).filter(Boolean));
const texts = [...packages].sort().map(p => {
  const { version, license } = JSON.parse(readFileSync(`node_modules/${p}/package.json`));
  return `${p} ${version} (${license})\n\n${readFileSync(`node_modules/${p}/LICENSE`, "utf8").trim()}\n`;
});
writeFileSync(out + "character.LICENSE.txt",
  "character.js には次のライブラリが入っています。\n\n" + texts.join("\n" + "-".repeat(72) + "\n\n"));
console.log(`static/character.js (${[...packages].join(", ")})`);
