/**
 * Writes song-parity.json: a song's light show as XI Booking's editor draws it, which internal/engine/song_test.go checks
 * the lights against. Run it again when either side's song shows or patterns change, from a checkout of
 * sophixi/xi-booking-software: npx tsx --tsconfig tsconfig.json <here>/song-parity.mts > <here>/song-parity.json
 */
import { readFileSync } from "node:fs";
import { venuePicture } from "@/lib/lighting-picture";
import type { SceneZone } from "@/lib/lighting-scenes";
import { songPainter } from "@/lib/lighting-song-picture";
import { readGrid, readShow } from "@/lib/lighting-songs";

const wall = JSON.parse(readFileSync("src/lib/lighting-parity.json", "utf8")).map;
const zone = (z: object) => ({ name: "", whiteOnly: false, rows: 1, kind: "color", spots: [], lights: 0, ...z }) as unknown as SceneZone;
const zones = [zone({ id: "stage", area: "Stage", cols: wall.xy.length }), zone({ id: "front", area: "Front", cols: 7, lights: 7 }), zone({ id: "array", area: "", kind: "array", whiteOnly: true, rows: 12, cols: 35 })];
const plan = venuePicture(zones, { Stage: { ...wall, xy: { stage: wall.xy }, at: { stage: wall.at } } } as never, {});

const pattern = (name: string, more = {}) => ({ mode: "pattern", pattern: name, color: "#ff2080", low: 0.2, ...more });
const block = (beat: number, beats: number, look: object, more = {}) => ({ beat, beats, look, ...more });
const raw = {
  lanes: [
    { area: "Stage", blocks: [
      block(0, 8, pattern("Chevron", { speed: 1.11, level: 0.6 })), block(8, 8, pattern("Build", { speed: 0.5, level: 0.3 }), { levelTo: 1, fadeIn: 2 }),
      block(16, 8, pattern("Bar Chase", { speed: 0.67, colors: ["#00ff40"], colorBy: "bars", colorEvery: 2 }), { pulse: { low: 40, high: 100, bar: false }, fadeIn: 1 }),
      block(24, 8, pattern("Wave", { speed: 0.83, wide: true }), { pulse: { low: 20, high: 90, bar: true } }),
      block(34, 6, pattern("Sparkle", { low: 0 }), { fadeIn: 3 }), block(40, 8, { mode: "solid", color: "#0040ff" }, { levelTo: 0.1 }),
    ] },
    { area: "Front", blocks: [
      block(0, 16, { mode: "solid", color: "#4c1d95", level: 0.3 }), block(16, 16, pattern("Ping Pong", { speed: 1.43, picks: [{ lights: [0, 6], look: { mode: "solid", color: "#ffffff", level: 0.5 } }], lightLevels: { 3: 0.5 } })),
      block(32, 16, pattern("Swap", { speed: 1.75, color2: "#4c1d95", wide: true })),
    ] },
    { area: "Other", blocks: [block(4, 20, pattern("Ripples", { level: 0.8 })), block(24, 24, pattern("Row Wave"), { fadeIn: 4 })] },
  ],
  hits: [
    { beat: 14, beats: 2, kind: "blackout", areas: ["Stage"] }, { beat: 16, beats: 2, kind: "white", level: 0.9 },
    { beat: 28, beats: 4, kind: "strobe", every: 1, color: "#ffd000", level: 0.8, areas: ["Front"] }, { beat: 36, beats: 3, kind: "colour", color: "#00ff00", level: 1 },
  ],
};
const grid = readGrid({ firstBeatMs: 120, downbeat: 1, beats: 48, tempo: [{ beat: 0, bpm: 120 }, { beat: 20, bpm: 126 }] })!;
const show = readShow(raw, grid.beats);
const draw = songPainter(grid, plan);
const samples = [];
for (let beat = 0.13; beat < 48; beat += 1.37) {
  const at = Math.round(beat * 1000) / 1000;
  samples.push({ beat: at, zones: Object.fromEntries(zones.map((z, i) => {
    const d = plan.zones.find((x) => x.id === z.id)!;
    const all = draw(show, zones[i], d, at)!.map((c) => c.match(/\d+/g)!.map(Number));
    return [z.id, z.id === "array" ? all.filter((_, k) => k % 11 === 0).map((c) => c[0]) : all];
  })) });
}
const rounded = plan.wide;
console.log(JSON.stringify({ map: wall, venue: { ...rounded, zones: Object.fromEntries(plan.zones.map((z) => [z.id, { xy: z.wide.map(([x, y]) => [x, y]), at: z.wide.map(([, , b, p]) => [b, p]) }])) }, show: { songId: "parity", version: 1, title: "", artist: "", grid, lanes: show.lanes, hits: show.hits }, samples }));
