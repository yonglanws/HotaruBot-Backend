import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { replaceDirectorySync } from "../src/atomic.mjs";

function makeRoot(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "ournotes-atomic-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  return root;
}

test("replaceDirectorySync swaps a fresh bundle into place", (t) => {
  const root = makeRoot(t);
  const target = path.join(root, "engine");
  const temp = path.join(root, "engine.tmp");
  fs.mkdirSync(target);
  fs.mkdirSync(temp);
  fs.writeFileSync(path.join(target, "old.txt"), "old");
  fs.writeFileSync(path.join(temp, "new.txt"), "new");

  replaceDirectorySync(temp, target);

  assert.equal(fs.existsSync(path.join(target, "new.txt")), true);
  assert.equal(fs.existsSync(path.join(target, "old.txt")), false);
  assert.equal(fs.existsSync(temp), false);
  assert.deepEqual(
    fs.readdirSync(root).filter((name) => name.includes(".old-")),
    []
  );
});

test("replaceDirectorySync restores the previous bundle when final rename fails", (t) => {
  const root = makeRoot(t);
  const target = path.join(root, "engine");
  const temp = path.join(root, "engine.tmp");
  fs.mkdirSync(target);
  fs.mkdirSync(temp);
  fs.writeFileSync(path.join(target, "old.txt"), "old");
  fs.writeFileSync(path.join(temp, "new.txt"), "new");

  const originalRename = fs.renameSync;
  let calls = 0;
  fs.renameSync = (from, to) => {
    calls += 1;
    if (calls === 2) {
      const error = new Error("synthetic EPERM");
      error.code = "EPERM";
      throw error;
    }
    return originalRename.call(fs, from, to);
  };
  t.after(() => {
    fs.renameSync = originalRename;
  });

  assert.throws(() => replaceDirectorySync(temp, target), /synthetic EPERM/);
  fs.renameSync = originalRename;
  assert.equal(fs.existsSync(path.join(target, "old.txt")), true);
  assert.equal(fs.existsSync(path.join(target, "new.txt")), false);
  assert.equal(fs.existsSync(temp), true);
});
