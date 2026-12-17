import { addAbortListener } from "node:events";
import { Worker } from "node:worker_threads";

export class PoolError extends Error {
  constructor(code, message) {
    super(message);
    this.code = code;
  }
}

export class Pool {
  constructor({ size, jobGraceMs, maxQueue }) {
    this.size = size;
    this.jobGraceMs = jobGraceMs;
    this.maxQueue = maxQueue;
    this.queue = [];
    this.slots = [];
    this.closing = null;
    this.readyPromise = new Promise((resolve, reject) => {
      this.resolveReady = resolve;
      this.rejectReady = reject;
    });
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
      restartTimer: null,
      info: null,
    };
    this.spawn(slot);
    return slot;
  }

  spawn(slot) {
    if (this.closing) return;
    const generation = ++slot.generation;
    slot.ready = false;
    slot.fatal = null;
    slot.dead = false;
    slot.stopping = false;
    const worker = new Worker(new URL("./thread.mjs", import.meta.url));
    slot.worker = worker;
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

  onMessage(slot, message) {
    if (message?.type === "ready") {
      slot.ready = true;
      slot.info = message;
      slot.failures = 0;
      this.markInitialSettled(slot);
      if (this.settled >= this.size) this.resolveReady();
      this.pump();
      return;
    }
    if (message?.type === "fatal") {
      slot.fatal = message.message || "worker failed to initialize";
      slot.dead = true;
      this.markInitialSettled(slot);
      if (this.settled >= this.size) {
        if (this.slots.some((entry) => entry.ready)) this.resolveReady();
        else this.rejectReady(new PoolError("unavailable", slot.fatal));
      }
      if (this.slots.every((entry) => entry.dead && !entry.restartTimer)) {
        this.rejectQueued(new PoolError("unavailable", slot.fatal));
      }
      return;
    }
    if (message?.type === "result" || message?.type === "error") {
      if (!slot.job) return;
      const job = slot.job;
      this.finishJob(slot);
      if (message.type === "result") job.resolve(message.result);
      else job.reject(new PoolError(message.code || "engine_error", message.message || "engine error"));
      this.pump();
    }
  }

  onWorkerFailure(slot, error) {
    slot.dead = true;
    const job = slot.job;
    this.finishJob(slot);
    if (job) job.reject(new PoolError("worker_failed", error.message));
    slot.fatal = error.message;
    slot.ready = false;
    slot.failures += 1;
    if (slot.failures <= 3) {
      slot.restartTimer = setTimeout(() => {
        slot.restartTimer = null;
        if (!this.closing && !slot.busy) this.spawn(slot);
      }, 1000);
    } else if (this.slots.every((entry) => entry.dead && !entry.restartTimer)) {
      this.rejectQueued(new PoolError("unavailable", slot.fatal || "no ournotes-deck worker thread is available"));
    }
    this.pump();
  }

  finishJob(slot) {
    if (slot.timer) {
      clearTimeout(slot.timer);
      slot.timer = null;
    }
    slot.busy = false;
    slot.job = null;
  }

  async submit(payload, timeLimitMs, signal) {
    signal?.throwIfAborted();
    if (this.closing) throw new PoolError("unavailable", "worker pool is closed");
    if (this.queue.length >= this.maxQueue) {
      throw new PoolError("busy", "worker queue is full");
    }
    if (this.slots.every((slot) => slot.dead && !slot.restartTimer)) {
      throw new PoolError("unavailable", "no ournotes-deck worker thread is available");
    }
    return new Promise((resolve, reject) => {
      const job = { payload, resolve, reject, timeLimitMs };
      if (signal) {
        job.abortSubscription = addAbortListener(signal, () => {
          const index = this.queue.indexOf(job);
          if (index === -1) return;
          this.queue.splice(index, 1);
          reject(signal.reason);
        });
      }
      this.queue.push(job);
      this.pump();
    });
  }

  rejectQueued(error) {
    for (const job of this.queue.splice(0)) {
      job.abortSubscription?.[Symbol.dispose]();
      job.reject(error);
    }
  }

  pump() {
    for (const slot of this.slots) {
      if (this.queue.length === 0) return;
      if (!slot.ready || slot.busy || slot.dead) continue;
      const job = this.queue.shift();
      // Once assigned, the job is governed by the normal result/deadline path.
      job.abortSubscription?.[Symbol.dispose]();
      job.abortSubscription = null;
      slot.busy = true;
      slot.job = job;
      const timeout = Math.max(5_000, job.timeLimitMs + this.jobGraceMs);
      slot.timer = setTimeout(() => this.onJobTimeout(slot), timeout);
      slot.worker.postMessage({ type: "job", id: slot.index, payload: job.payload });
    }
  }

  async onJobTimeout(slot) {
    const job = slot.job;
    this.finishJob(slot);
    if (job) job.reject(new PoolError("timeout", "ournotes-deck search exceeded its deadline"));
    slot.ready = false;
    slot.dead = true;
    slot.stopping = true;
    const worker = slot.worker;
    try {
      await worker.terminate();
    } catch {
      // ignore
    }
    slot.failures = 0;
    this.spawn(slot);
    this.pump();
  }

  catalog(line) {
    for (const slot of this.slots) {
      const entry = slot.info?.datasets?.[line];
      if (entry?.catalog) return entry.catalog;
    }
    return null;
  }

  status() {
    const ready = this.slots.find((slot) => slot.ready);
    const datasets = ready?.info?.datasets ?? null;
    return {
      size: this.size,
      ready: this.slots.filter((slot) => slot.ready).length,
      busy: this.slots.filter((slot) => slot.busy).length,
      queued: this.queue.length,
      fatal: this.slots.filter((slot) => slot.fatal).map((slot) => slot.fatal),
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
      datasetErrors: ready?.info?.datasetErrors ?? null,
      engine: ready?.info?.engine ?? null,
    };
  }

  async close() {
    if (!this.closing) {
      this.rejectQueued(new PoolError("unavailable", "worker pool is closed"));
      this.closing = Promise.all(
        this.slots.map((slot) => {
          const job = slot.job;
          slot.dead = true;
          slot.ready = false;
          if (slot.restartTimer) {
            clearTimeout(slot.restartTimer);
            slot.restartTimer = null;
          }
          this.finishJob(slot);
          job?.reject(new PoolError("worker_failed", "worker pool is closed"));
          return slot.worker?.terminate();
        })
      );
    }
    await this.closing;
  }
}
