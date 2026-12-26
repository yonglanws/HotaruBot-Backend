import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";

const STALE_BACKUP_AGE_MS = 10 * 60 * 1000;

function cleanupStaleBackups(targetDir, excludeName) {
  const parent = path.dirname(targetDir);
  const prefix = `${path.basename(targetDir)}.old-`;
  const cutoff = Date.now() - STALE_BACKUP_AGE_MS;
  let names;
  try {
    names = fs.readdirSync(parent);
  } catch {
    return;
  }
  for (const name of names) {
    if (!name.startsWith(prefix) || name === excludeName) continue;
    const full = path.join(parent, name);
    try {
      const stat = fs.lstatSync(full);
      // Never follow or remove symlinks or non-directory files.
      if (!stat.isDirectory() || stat.mtimeMs > cutoff) continue;
      fs.rmSync(full, { recursive: true, force: true });
    } catch {
      // Best-effort cleanup of abandoned backups from interrupted runs.
    }
  }
}

// Atomically replace a directory with a freshly built one. The previous
// directory is renamed aside first and restored if the final rename fails, so
// a Windows/EPERM failure cannot leave the operator without a working bundle.
export function replaceDirectorySync(tempDir, targetDir) {
  cleanupStaleBackups(targetDir, null);
  const backup = `${targetDir}.old-${process.pid}-${Date.now()}-${crypto.randomBytes(4).toString("hex")}`;
  let movedOld = false;
  try {
    try {
      fs.renameSync(targetDir, backup);
      movedOld = true;
    } catch (error) {
      if (error?.code !== "ENOENT") throw error;
    }
    fs.renameSync(tempDir, targetDir);
  } catch (error) {
    if (movedOld) {
      try {
        // Never delete the only remaining copy of the old bundle here.
        if (!fs.existsSync(targetDir)) fs.renameSync(backup, targetDir);
      } catch {
        // Keep the backup if it cannot be restored; the caller still receives
        // the original failure.
      }
    }
    throw error;
  }
  if (movedOld) {
    try {
      fs.rmSync(backup, { recursive: true, force: true });
    } catch {
      // Best-effort cleanup; the new target is already in place.
    }
  }
}
