// Bounded contiguous byte accumulator. Growing one Buffer in place avoids
// retaining one array entry (and Buffer object) per tiny network chunk, which
// would otherwise let a byte-limited body/download allocate millions of
// objects before its size limit is reached.

export class ByteAccumulator {
  constructor(limit) {
    const numeric = Number(limit);
    this.limit = Number.isSafeInteger(numeric) && numeric >= 0 ? numeric : 0;
    this.buffer = Buffer.alloc(0);
    this.length = 0;
    this.capacity = 0;
  }

  append(chunk) {
    if (!(chunk instanceof Uint8Array)) {
      throw new TypeError("chunk must be a Uint8Array");
    }
    const bytes = Buffer.isBuffer(chunk)
      ? chunk
      : Buffer.from(chunk.buffer, chunk.byteOffset, chunk.byteLength);
    const nextLength = this.length + bytes.length;
    if (nextLength > this.limit) {
      const error = new RangeError("byte limit exceeded");
      error.code = "too_large";
      throw error;
    }
    if (nextLength > this.capacity) {
      const doubled = this.capacity === 0 ? 0 : this.capacity * 2;
      const wanted = Math.max(nextLength, doubled);
      const capacity = Math.min(this.limit, wanted);
      const next = Buffer.allocUnsafe(capacity);
      if (this.length > 0) this.buffer.copy(next, 0, 0, this.length);
      this.buffer = next;
      this.capacity = capacity;
    }
    if (bytes.length > 0) bytes.copy(this.buffer, this.length);
    this.length = nextLength;
    return this.length;
  }

  toBuffer() {
    return this.buffer.subarray(0, this.length);
  }
}
