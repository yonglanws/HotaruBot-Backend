import { addAbortListener } from "node:events";
import { Worker } from "node:worker_threads";

export class PoolError extends Error {
  constructor(code, message, field = null) {
    super(message);
    this.code = code;
    this.field = field;
  }
}

function datasetKeyOf(info) {
  const datasets = info?.datasets;
  if (!datasets || typeof datasets !== "object") return "{}";
  return JSON.stringify(
    Object.keys(datasets)
      .sort()
      .map((line) => [line, datasets[line]?.sha256 ?? null])
  );
}

function isLocalSerializationError(error) {
  return (
    error instanceof RangeError ||
    error?.name === "DataCloneError" ||
    error?.code === "ERR_INVALID_ARG_TYPE" ||
    error?.code === "ERR_DATA_CLONE_ERROR"
  );
}

export class Pool {
  constructor({
    size,
    jobGraceMs,
    maxQueue,
    maxQueueBytes = Infinity,
    initTimeoutMs = 120_000,
    workerMaxOldGenerationSizeMb = 0,
  }) {
    this.size = size;
    this.jobGraceMs = jobGraceMs;
    this.maxQueue = maxQueue;
    this.maxQueueBytes = maxQueueBytes;
    this.initTimeoutMs =
      Number.isFinite(initTimeoutMs) && initTimeoutMs > 0 ? Math.trunc(initTimeoutMs) : 120_000;
    this.workerMaxOldGenerationSizeMb =
      Number.isFinite(workerMaxOldGenerationSizeMb) && workerMaxOldGenerationSizeMb > 0
        ? Math.trunc(workerMaxOldGenerationSizeMb)
        : 0;
    this.nextJobId = 1;
    this.queuedBytes = 0;
    this.activeBytes = 0;
    this.reservedBytes = 0;
    this.reservations = new Set();
    this.terminations = new Set();
    this.terminatingWorkers = new WeakMap();
    this.queue = [];
    this.slots = [];
    this.closing = null;
    this.datasetGeneration = null;
    this.readyPromise = new Promise((resolve, reject) => {
      this.resolveReady = resolve;
      this.rejectReady = reject;
    });
    this.startupWaiters = [];
    this.settled = 0;
    for (let index = 0; index < size; index++) {
      this.slots.push(this.createSlot(index));
    }
  }

  createSlot(index) {
    const slot = {
      index,
      worker: null,
      ready: false,
      busy: false,
      fatal: null,
      dead: false,
      stopping: false,
      initialSettled: false,
      failures: 0,
      generation: 0,
      job: null,
      timer: null,
      initTimer: null,
      restartTimer: null,
      info: null,
      datasetKey: null,
      stale: false,
      fatalInit: false,
    };
    this.spawn(slot);
    return slot;
  }

  isServing(slot) {
    return slot.ready && !slot.dead && !slot.stale;
  }

  spawn(slot) {
    if (this.closing) return;
    const generation = ++slot.generation;
    slot.ready = false;
    slot.fatal = null;
    slot.dead = false;
    slot.stopping = false;
    slot.stale = false;
    slot.fatalInit = false;
    slot.info = null;
    slot.datasetKey = null;
    let worker;
    try {
      const options = this.workerMaxOldGenerationSizeMb
        ? { resourceLimits: { maxOldGenerationSizeMb: this.workerMaxOldGenerationSizeMb } }
        : undefined;
      worker = new Worker(new URL("./thread.mjs", import.meta.url), options);
    } catch (error) {
      slot.worker = null;
      this.onSlotFailure(slot, error, { rejectCode: "worker_failed" });
      return;
    }
    slot.worker = worker;
    this.clearInitTimer(slot);
    slot.initTimer = setTimeout(() => {
      slot.initTimer = null;
      if (slot.generation !== generation || slot.dead || slot.ready || slot.worker !== worker) {
        return;
      }
      this.onInitTimeout(slot);
    }, this.initTimeoutMs);
    slot.initTimer.unref?.();
    worker.on("message", (message) => {
      if (slot.generation !== generation || slot.dead) return;
      this.onMessage(slot, message);
    });
    worker.on("error", (error) => {
      if (slot.generation !== generation || slot.dead) return;
      this.onWorkerFailure(slot, error);
    });
    worker.on("exit", (code) => {
      if (slot.generation !== generation || slot.dead) return;
      if (slot.stopping) return;
      this.onWorkerFailure(slot, new Error(`worker exited with code ${code}`));
    });
  }

  markInitialSettled(slot) {
    if (slot.initialSettled) return;
    slot.initialSettled = true;
    this.settled += 1;
  }

  settleInitialReady(failureMessage) {
    if (this.slots.some((entry) => this.isServing(entry))) {
      this.resolveReady();
      return;
    }
    if (this.settled < this.size) return;
    this.rejectReady(new PoolError("unavailable", failureMessage));
  }

  startupError() {
    return new PoolError(
      "unavailable",
      this.slots.find((slot) => slot.fatal)?.fatal || "no ournotes-deck worker thread is available"
    );
  }

  startupExhausted() {
    return this.slots.every((slot) => slot.dead && !slot.restartTimer);
  }

  // After readyPromise rejects on an initial failure the pool may still be
  // retrying slots in the background. Resolve once either a slot is serving
  // again or every slot has exhausted its restart budget.
  startupOutcome() {
    if (this.closing) {
      return Promise.resolve({ ok: false, error: new PoolError("unavailable", "worker pool is closed") });
    }
    if (this.slots.some((slot) => this.isServing(slot))) return Promise.resolve({ ok: true });
    if (this.startupExhausted()) return Promise.resolve({ ok: false, error: this.startupError() });
    return new Promise((resolve) => this.startupWaiters.push(resolve));
  }

  notifyStartupWaiters() {
    if (this.startupWaiters.length === 0) return;
    if (this.slots.some((slot) => this.isServing(slot))) {
      for (const resolve of this.startupWaiters.splice(0)) resolve({ ok: true });
      return;
    }
    if (this.startupExhausted()) {
      const error = this.startupError();
      for (const resolve of this.startupWaiters.splice(0)) resolve({ ok: false, error });
    }
  }

  clearInitTimer(slot) {
    if (!slot.initTimer) return;
    clearTimeout(slot.initTimer);
    slot.initTimer = null;
  }

  terminateSlotWorker(slot) {
    this.clearInitTimer(slot);
    const worker = slot.worker;
    slot.worker = null;
    return this.terminateWorker(worker);
  }

  terminateWorker(worker) {
    if (!worker || typeof worker.terminate !== "function") return Promise.resolve();
    const existing = this.terminatingWorkers.get(worker);
    if (existing) return existing;
    let promise;
    try {
      promise = Promise.resolve(worker.terminate()).catch(() => {});
    } catch {
      promise = Promise.resolve();
    }
    this.terminatingWorkers.set(worker, promise);
    this.terminations.add(promise);
    const cleanup = () => {
      this.terminations.delete(promise);
    };
    promise.then(cleanup, cleanup);
    return promise;
  }

  scheduleRestart(slot) {
    if (slot.restartTimer || this.closing) return;
    slot.restartTimer = setTimeout(() => {
      slot.restartTimer = null;
      if (!this.closing) this.spawn(slot);
    }, 1000);
    slot.restartTimer.unref?.();
  }

  onMessage(slot, message) {
    if (message?.type === "ready") {
      this.clearInitTimer(slot);
      slot.ready = true;
      slot.info = message;
      slot.failures = 0;
      slot.fatal = null;
      slot.stale = false;
      slot.fatalInit = false;
      const key = datasetKeyOf(message);
      slot.datasetKey = key;
      if (this.datasetGeneration === null) {
        this.datasetGeneration = key;
      } else if (key !== this.datasetGeneration) {
        this.datasetGeneration = key;
        for (const other of this.slots) {
          if (other === slot || !other.ready) continue;
          if (other.datasetKey !== key) {
            other.stale = true;
            if (!other.busy) this.recycleStaleSlot(other);
          }
        }
      }
      this.markInitialSettled(slot);
      this.settleInitialReady(slot.fatal || "no ournotes-deck worker thread is available");
      this.notifyStartupWaiters();
      this.pump();
      return;
    }
    if (message?.type === "fatal") {
      const fatalMessage =
        typeof message?.message === "string" && message.message
          ? message.message.slice(0, 512)
          : "worker failed to initialize";
      if (!slot.initialSettled) {
        // Keep startup fail-fast semantics, but schedule recovery so a transient
        // initialization error does not permanently kill the slot.
        slot.fatal = fatalMessage;
        slot.fatalInit = true;
        slot.dead = true;
        slot.ready = false;
        slot.stale = false;
        slot.info = null;
        slot.datasetKey = null;
        this.terminateSlotWorker(slot);
        this.markInitialSettled(slot);
        this.settleInitialReady(fatalMessage);
        if (!this.slots.some((entry) => !entry.dead)) {
          this.rejectQueued(new PoolError("unavailable", fatalMessage));
        }
        slot.failures += 1;
        if (slot.failures <= 3) this.scheduleRestart(slot);
        else if (!this.slots.some((entry) => entry.dead && entry.restartTimer)) {
          this.settleInitialReady(fatalMessage);
        }
        this.notifyStartupWaiters();
        return;
      }
      this.onSlotFailure(slot, new Error(fatalMessage), {
        rejectCode: "worker_failed",
        fatalInit: true,
      });
      return;
    }
    if (message?.type === "result" || message?.type === "error") {
      if (!slot.job) return;
      // Real threads echo the job id; mocks that omit id remain compatible.
      if (message.id !== undefined && message.id !== slot.job.id) return;
      const job = slot.job;
      this.finishJob(slot);
      if (message.type === "result") job.resolve(message.result);
      else {
        job.reject(
          new PoolError(
            typeof message.code === "string" && message.code ? message.code.slice(0, 64) : "engine_error",
            typeof message.message === "string" && message.message
              ? message.message.slice(0, 512)
              : "engine error",
            typeof message.field === "string" && message.field ? message.field.slice(0, 128) : null
          )
        );
      }
      if (slot.stale && !slot.dead) this.recycleStaleSlot(slot);
      this.pump();
    }
  }

  onInitTimeout(slot) {
    const message = `worker initialization timed out after ${this.initTimeoutMs} ms`;
    if (slot.initialSettled) {
      // A slot respawned after startup (recycle or job timeout) is governed by
      // the same fail-fast rules as a post-ready fatal error: surface queued
      // failures immediately when no slot can still become ready, and keep the
      // bounded restart budget.
      this.onSlotFailure(slot, new Error(message), {
        rejectCode: "worker_failed",
        fatalInit: true,
      });
      return;
    }
    slot.ready = false;
    slot.dead = true;
    slot.stale = false;
    slot.fatal = message;
    slot.fatalInit = true;
    slot.info = null;
    slot.datasetKey = null;
    this.terminateSlotWorker(slot);
    slot.failures += 1;
    this.markInitialSettled(slot);
    this.settleInitialReady(message);
    if (!this.slots.some((entry) => !entry.dead)) {
      this.rejectQueued(new PoolError("unavailable", message));
    }
    if (slot.failures <= 3) this.scheduleRestart(slot);
    else if (!this.slots.some((entry) => entry.dead && entry.restartTimer)) {
      this.settleInitialReady(message);
    }
    this.notifyStartupWaiters();
    this.pump();
  }

  onWorkerFailure(slot, error) {
    this.onSlotFailure(slot, error, { rejectCode: "worker_failed" });
  }

  onSlotFailure(slot, error, { rejectCode = "worker_failed", fatalInit = false } = {}) {
    slot.dead = true;
    slot.ready = false;
    slot.stale = false;
    slot.fatalInit = fatalInit;
    slot.info = null;
    slot.datasetKey = null;
    const job = slot.job;
    this.finishJob(slot);
    if (job) job.reject(new PoolError(rejectCode, error?.message || "worker failed"));
    slot.fatal = error?.message || "worker failed";
    this.terminateSlotWorker(slot);
    slot.failures += 1;
    if (slot.failures <= 3) {
      this.scheduleRestart(slot);
    } else {
      // The slot exhausted its retry budget. Treat its initial startup as
      // settled so a pool where every slot failed before ready still rejects
      // readyPromise instead of hanging forever.
      this.markInitialSettled(slot);
      this.settleInitialReady(slot.fatal || "no ournotes-deck worker thread is available");
    }
    if (fatalInit && !this.slots.some((entry) => !entry.dead)) {
      this.rejectQueued(new PoolError("unavailable", slot.fatal));
    }
    if (this.slots.every((entry) => entry.dead && !entry.restartTimer)) {
      this.rejectQueued(
        new PoolError("unavailable", slot.fatal || "no ournotes-deck worker thread is available")
      );
    }
    this.notifyStartupWaiters();
    this.pump();
  }

  recycleStaleSlot(slot) {
    if (this.closing || slot.dead || slot.stopping) return;
    slot.ready = false;
    slot.stale = false;
    slot.info = null;
    slot.datasetKey = null;
    slot.stopping = true;
    this.terminateSlotWorker(slot);
    this.spawn(slot);
  }

  finishJob(slot) {
    if (slot.timer) {
      clearTimeout(slot.timer);
      slot.timer = null;
    }
    const job = slot.job;
    if (job) {
      if (job.sizeBytes > 0) {
        this.activeBytes = Math.max(0, this.activeBytes - job.sizeBytes);
      }
      job.payload = null;
    }
    slot.busy = false;
    slot.job = null;
  }

  detachJob(job) {
    if (job.timer) {
      clearTimeout(job.timer);
      job.timer = null;
    }
    job.abortSubscription?.[Symbol.dispose]?.();
    job.abortSubscription = null;
  }

  normalizeSize(sizeBytes) {
    return Number.isFinite(sizeBytes) && sizeBytes > 0 ? Math.trunc(sizeBytes) : 0;
  }

  bufferedBytes() {
    return this.queuedBytes + this.activeBytes + this.reservedBytes;
  }

  assertSlotsAvailable() {
    if (
      this.slots.every(
        (slot) => slot.dead && (slot.fatalInit || !(slot.restartTimer || slot.stopping))
      )
    ) {
      throw new PoolError("unavailable", "no ournotes-deck worker thread is available");
    }
  }

  checkByteBudget(sizeBytes) {
    if (
      this.maxQueueBytes !== Infinity &&
      this.bufferedBytes() + sizeBytes > this.maxQueueBytes
    ) {
      throw new PoolError("busy", "worker queue is full");
    }
  }

  reserve(sizeBytes = 0) {
    if (this.closing) throw new PoolError("unavailable", "worker pool is closed");
    this.assertSlotsAvailable();
    const size = this.normalizeSize(sizeBytes);
    if (this.queue.length + this.reservations.size >= this.maxQueue) {
      throw new PoolError("busy", "worker queue is full");
    }
    this.checkByteBudget(size);
    const reservation = {
      pool: this,
      sizeBytes: size,
      released: false,
      resize: (nextSizeBytes) => this.resizeReservation(reservation, nextSizeBytes),
      release: () => this.releaseReservation(reservation),
    };
    this.reservations.add(reservation);
    this.reservedBytes += size;
    return reservation;
  }

  resizeReservation(reservation, sizeBytes) {
    if (!reservation || reservation.pool !== this || reservation.released) {
      throw new PoolError("unavailable", "reservation is not active");
    }
    const next = this.normalizeSize(sizeBytes);
    const delta = next - reservation.sizeBytes;
    if (delta > 0) this.checkByteBudget(delta);
    if (delta !== 0) {
      this.reservedBytes = Math.max(0, this.reservedBytes + delta);
    }
    reservation.sizeBytes = next;
  }

  releaseReservation(reservation) {
    if (!reservation || reservation.released || reservation.pool !== this) return;
    reservation.released = true;
    this.reservations.delete(reservation);
    this.reservedBytes = Math.max(0, this.reservedBytes - reservation.sizeBytes);
  }

  consumeReservation(reservation, sizeBytes) {
    if (!reservation || reservation.pool !== this || reservation.released) {
      throw new PoolError("unavailable", "reservation is not active");
    }
    try {
      this.resizeReservation(
        reservation,
        Math.max(this.normalizeSize(sizeBytes), reservation.sizeBytes)
      );
      const size = reservation.sizeBytes;
      this.releaseReservation(reservation);
      return size;
    } catch (error) {
      this.releaseReservation(reservation);
      throw error;
    }
  }

  async submit(payload, timeLimitMs, signal, sizeBytes = 0, reservation = null) {
    let size = this.normalizeSize(sizeBytes);
    if (reservation) size = this.consumeReservation(reservation, size);
    signal?.throwIfAborted();
    if (this.closing) throw new PoolError("unavailable", "worker pool is closed");
    if (this.queue.length + this.reservations.size >= this.maxQueue) {
      throw new PoolError("busy", "worker queue is full");
    }
    this.checkByteBudget(size);
    this.assertSlotsAvailable();
    const limit =
      Number.isFinite(timeLimitMs) && timeLimitMs > 0
        ? Math.min(10_000, Math.trunc(timeLimitMs))
        : 10_000;
    const timeoutMs = Math.max(5_000, limit + this.jobGraceMs);
    return new Promise((resolve, reject) => {
      const job = {
        id: this.nextJobId++,
        payload,
        resolve,
        reject,
        timeLimitMs: limit,
        sizeBytes: size,
        deadline: Date.now() + timeoutMs,
        timer: null,
        abortSubscription: null,
      };
      job.timer = setTimeout(() => {
        const index = this.queue.indexOf(job);
        if (index === -1) return;
        this.queue.splice(index, 1);
        this.queuedBytes = Math.max(0, this.queuedBytes - job.sizeBytes);
        this.detachJob(job);
        reject(new PoolError("timeout", "ournotes-deck search exceeded its deadline"));
      }, timeoutMs);
      job.timer.unref?.();
      if (signal) {
        job.abortSubscription = addAbortListener(signal, () => {
          const index = this.queue.indexOf(job);
          if (index === -1) return;
          this.queue.splice(index, 1);
          this.queuedBytes = Math.max(0, this.queuedBytes - job.sizeBytes);
          this.detachJob(job);
          reject(signal.reason);
        });
      }
      this.queue.push(job);
      this.queuedBytes += size;
      this.pump();
    });
  }

  rejectQueued(error) {
    for (const job of this.queue.splice(0)) {
      this.queuedBytes = Math.max(0, this.queuedBytes - job.sizeBytes);
      this.detachJob(job);
      job.reject(error);
    }
    this.queuedBytes = 0;
  }

  pump() {
    for (const slot of this.slots) {
      if (this.queue.length === 0) return;
      if (!this.isServing(slot) || slot.busy) continue;
      while (this.queue.length > 0) {
        const job = this.queue.shift();
        this.queuedBytes = Math.max(0, this.queuedBytes - job.sizeBytes);
        if (Date.now() >= job.deadline) {
          this.detachJob(job);
          job.reject(new PoolError("timeout", "ournotes-deck search exceeded its deadline"));
          continue;
        }
        // Once assigned, the job is governed by a full execution+grace budget;
        // time already spent waiting in the queue must not shorten its slot timer.
        this.detachJob(job);
        slot.busy = true;
        slot.job = job;
        if (job.sizeBytes > 0) this.activeBytes += job.sizeBytes;
        const hardMs = Math.max(5_000, (job.timeLimitMs || 10_000) + this.jobGraceMs);
        slot.timer = setTimeout(() => {
          this.onJobTimeout(slot).catch(() => {});
        }, hardMs);
        slot.timer.unref?.();
        try {
          slot.worker.postMessage({ type: "job", id: job.id, payload: job.payload });
          // The worker now owns the structured clone; release the main-thread
          // copy so queued/active byte accounting matches retained payloads.
          job.payload = null;
        } catch (error) {
          this.finishJob(slot);
          if (isLocalSerializationError(error)) {
            // Local structured-clone failed before the worker received anything;
            // the thread itself is healthy and must not be terminated.
            job.reject(
              new PoolError("invalid_request", "request payload could not be serialized for worker")
            );
            this.pump();
          } else {
            job.reject(new PoolError("worker_failed", "worker postMessage failed"));
            this.onSlotFailure(slot, error, { rejectCode: "worker_failed" });
          }
        }
        break;
      }
    }
  }

  async onJobTimeout(slot) {
    const job = slot.job;
    this.finishJob(slot);
    if (job) job.reject(new PoolError("timeout", "ournotes-deck search exceeded its deadline"));
    slot.ready = false;
    slot.dead = true;
    slot.stale = false;
    slot.info = null;
    slot.datasetKey = null;
    slot.stopping = true;
    await this.terminateSlotWorker(slot);
    if (this.closing) return;
    slot.failures = 0;
    slot.stopping = false;
    this.spawn(slot);
    this.pump();
  }

  catalog(line) {
    for (const slot of this.slots) {
      if (!this.isServing(slot)) continue;
      const entry = slot.info?.datasets?.[line];
      if (entry?.catalog) return entry.catalog;
    }
    return null;
  }

  status() {
    const serving = this.slots.filter((slot) => this.isServing(slot));
    const ready = serving[0];
    const datasets = ready?.info?.datasets ?? null;
    return {
      size: this.size,
      ready: serving.length,
      busy: this.slots.filter((slot) => slot.busy).length,
      queued: this.queue.length,
      queuedBytes: this.queuedBytes,
      activeBytes: this.activeBytes,
      reservedBytes: this.reservedBytes,
      bufferedBytes: this.bufferedBytes(),
      // Internal fatal/dataset strings can carry host paths or URLs; the
      // operator-facing status endpoint gets bounded category labels only.
      fatal: this.slots
        .filter((slot) => slot.fatal)
        .map((slot) => (slot.fatalInit ? "worker initialization failed" : "worker unavailable")),
      datasets: datasets
        ? Object.fromEntries(
            Object.entries(datasets).map(([line, entry]) => [
              line,
              {
                region: entry.region,
                sha256: entry.sha256,
                bytes: entry.bytes,
                events: entry.events,
                musics: entry.musics,
                challenges: entry.challenges,
              },
            ])
          )
        : null,
      datasetErrors: ready?.info?.datasetErrors
        ? Object.fromEntries(Object.keys(ready.info.datasetErrors).map((line) => [line, "dataset unavailable"]))
        : null,
      engine: ready?.info?.engine ?? null,
    };
  }

  async close() {
    if (!this.closing) {
      this.rejectQueued(new PoolError("unavailable", "worker pool is closed"));
      for (const reservation of this.reservations) {
        reservation.released = true;
      }
      this.reservations.clear();
      this.reservedBytes = 0;
      this.closing = Promise.resolve().then(async () => {
        // Unblock startupOutcome() callers when shutdown happens while a
        // failed pool is still waiting for a background restart.
        for (const resolve of this.startupWaiters.splice(0)) {
          resolve({ ok: false, error: new PoolError("unavailable", "worker pool is closed") });
        }
        const terminating = [];
        for (const slot of this.slots) {
          const job = slot.job;
          slot.dead = true;
          slot.ready = false;
          slot.stale = false;
          slot.info = null;
          slot.datasetKey = null;
          this.clearInitTimer(slot);
          if (slot.restartTimer) {
            clearTimeout(slot.restartTimer);
            slot.restartTimer = null;
          }
          this.finishJob(slot);
          job?.reject(new PoolError("worker_failed", "worker pool is closed"));
          terminating.push(this.terminateSlotWorker(slot));
        }
        this.queuedBytes = 0;
        this.activeBytes = 0;
        await Promise.allSettled(terminating);
        while (this.terminations.size > 0) {
          await Promise.allSettled([...this.terminations]);
        }
      });
    }
    await this.closing;
  }
}
