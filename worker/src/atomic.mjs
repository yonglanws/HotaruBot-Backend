import fs from "node:fs";

// Atomically replace a directory with a freshly built one. The previous
// directory is renamed aside first and restored if the final rename fails, so
// a Windows/EPERM failure cannot leave the operator without a working bundle.
export function replaceDirectorySync(tempDir, targetDir) {
  const backup = `${targetDir}.old-${process.pid}-${Date.now()}`;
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
        if (!fs.existsSync(targetDir)) fs.renameSync(backup, targetDir);
        else fs.rmSync(backup, { recursive: true, force: true });
      } catch {
        // Keep the backup if it cannot be restored or removed; the caller
        // still receives the original failure.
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
