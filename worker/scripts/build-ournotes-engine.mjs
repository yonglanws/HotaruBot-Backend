// Builds the pinned StarMoe-org/ournotes-deck recommendation WASM and its
// wasm-bindgen web glue into one runtime bundle (runtime.json + JS + WASM +
// upstream licenses). The source checkout and Cargo output stay under ignored
// worker/.engine-src and worker/.engine-target; the output defaults to
// worker/engine and can be loaded with OURNOTES_DECK_RUNTIME_URL=file:///...
//
//   node scripts/build-ournotes-engine.mjs [--out DIR] [--source DIR]
//
// Requires Git, Cargo with the wasm32-unknown-unknown target, and
// wasm-bindgen CLI 0.2.127.
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { copyFileSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  OURNOTES_DECK_COMMIT as commit,
  OURNOTES_DECK_LICENSES as licenses,
  OURNOTES_DECK_REPOSITORY as repository,
  OURNOTES_DECK_VERSION as version,
  OURNOTES_WASM_BINDGEN_VERSION as wasmBindgenVersion,
} from "../src/engine-pin.mjs";
import { replaceDirectorySync } from "../src/atomic.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const args = process.argv.slice(2);
let customOut = null;
let customSource = null;
for (let i = 0; i < args.length; i++) {
  if (args[i] === "--out") {
    if (!args[i + 1]) throw new Error("--out requires a directory path");
    customOut = path.resolve(args[++i]);
  } else if (args[i] === "--source") {
    if (!args[i + 1]) throw new Error("--source requires a directory path");
    customSource = path.resolve(args[++i]);
  } else {
    throw new Error(`Unknown build-ournotes-engine option: ${args[i]}`);
  }
}

const output = customOut ?? path.join(root, "engine");
const source = customSource ?? path.join(root, ".engine-src");
const targetDir = process.env.OURNOTES_DECK_TARGET_DIR
  ? path.resolve(process.env.OURNOTES_DECK_TARGET_DIR)
  : path.join(root, ".engine-target");

function run(command, cmdArgs, options = {}) {
  try {
    return execFileSync(command, cmdArgs, {
      cwd: options.cwd ?? root,
      encoding: "utf8",
      env: { ...process.env, ...(options.env ?? {}) },
      stdio: options.stdio ?? ["ignore", "pipe", "pipe"],
    });
  } catch (error) {
    const details = [error?.stdout, error?.stderr].filter(Boolean).join("\n").trim();
    throw new Error(`Command failed: ${command} ${cmdArgs.join(" ")}${details ? "\n" + details : ""}`);
  }
}

let bindgenVersion;
try {
  bindgenVersion = run("wasm-bindgen", ["--version"]).trim().split(/\s+/).pop();
} catch {
  throw new Error(
    `wasm-bindgen CLI ${wasmBindgenVersion} is required: cargo install wasm-bindgen-cli --version ${wasmBindgenVersion} --locked`
  );
}
if (bindgenVersion !== wasmBindgenVersion) {
  throw new Error(`wasm-bindgen ${bindgenVersion} differs from the engine's pinned ${wasmBindgenVersion}`);
}
try {
  const installed = run("rustup", ["target", "list", "--installed"]).split(/\r?\n/);
  if (!installed.includes("wasm32-unknown-unknown")) {
    run("rustup", ["target", "add", "wasm32-unknown-unknown"], { stdio: "inherit" });
  }
} catch {
  // Non-rustup toolchain; cargo build below verifies wasm32-unknown-unknown availability.
}

if (!existsSync(path.join(source, ".git"))) {
  mkdirSync(source, { recursive: true });
  run("git", ["init", "-q"], { cwd: source });
  run("git", ["remote", "add", "origin", repository], { cwd: source });
  run("git", ["fetch", "--depth", "1", "origin", commit], { cwd: source });
  run("git", ["checkout", "-q", "--detach", "FETCH_HEAD"], { cwd: source });
} else {
  const current = run("git", ["rev-parse", "HEAD"], { cwd: source }).trim();
  if (run("git", ["status", "--porcelain"], { cwd: source }).trim()) {
    throw new Error("ournotes-deck checkout has local changes: " + source);
  }
  if (current !== commit) {
    run("git", ["fetch", "--depth", "1", "origin", commit], { cwd: source });
    run("git", ["checkout", "-q", "--detach", "FETCH_HEAD"], { cwd: source });
  }
}

run(
  "cargo",
  [
    "build",
    "--locked",
    "--release",
    "--target",
    "wasm32-unknown-unknown",
    "--manifest-path",
    path.join(source, "wasm/recommend/Cargo.toml"),
    "--target-dir",
    targetDir,
  ],
  { env: { OURNOTES_DECK_COMMIT: commit }, stdio: "inherit" }
);

const wasm = path.join(targetDir, "wasm32-unknown-unknown/release/ournotes_recommend_wasm.wasm");
mkdirSync(path.dirname(output), { recursive: true });
const tempOutput = `${output}.tmp-${process.pid}-${Date.now()}`;
rmSync(tempOutput, { recursive: true, force: true });
mkdirSync(tempOutput, { recursive: true });
try {
  run("wasm-bindgen", ["--target", "web", "--out-dir", tempOutput, wasm], { stdio: "inherit" });
  for (const name of licenses) copyFileSync(path.join(source, name), path.join(tempOutput, name));

  const file = (name) => {
    const bytes = readFileSync(path.join(tempOutput, name));
    return { url: name, bytes: bytes.length, sha256: createHash("sha256").update(bytes).digest("hex") };
  };
  writeFileSync(
    path.join(tempOutput, "runtime.json"),
    JSON.stringify(
      {
        model: { name: "ournotes-deck", version, source: repository, commit, wasmBindgen: wasmBindgenVersion },
        js: file("ournotes_recommend_wasm.js"),
        wasm: file("ournotes_recommend_wasm_bg.wasm"),
      },
      null,
      2
    ) + "\n"
  );
  replaceDirectorySync(tempOutput, output);
} catch (error) {
  rmSync(tempOutput, { recursive: true, force: true });
  throw error;
}
console.log(
  `Built pinned ournotes-deck ${version} (${commit.slice(0, 12)}) runtime: ${path.join(output, "runtime.json")}`
);
