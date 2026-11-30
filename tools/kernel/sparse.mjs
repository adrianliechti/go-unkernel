// Write the KWSPARS1 format read by roomette.Seed. Only allocated ext4
// metadata needs space in the empty disk template.
import { closeSync, fstatSync, openSync, readSync, writeFileSync } from "node:fs";
import { gzipSync } from "node:zlib";

const blockSize = 4096;
const zero = Buffer.alloc(blockSize);
const chunk = Buffer.alloc(1024 * 1024);
const fd = openSync(process.argv[2], "r");
const size = fstatSync(fd).size;
if (size % blockSize) throw new Error("unaligned disk size");
const indices = [], blocks = [];
for (let pos = 0; pos < size;) {
    const length = Math.min(chunk.length, size - pos);
    let filled = 0;
    while (filled < length) {
        const n = readSync(fd, chunk, filled, length - filled, pos + filled);
        if (n === 0) throw new Error("short disk image");
        filled += n;
    }
    for (let offset = 0; offset < length; offset += blockSize) {
        const block = chunk.subarray(offset, offset + blockSize);
        if (!block.equals(zero)) {
            indices.push((pos + offset) / blockSize);
            blocks.push(Buffer.from(block));
        }
    }
    pos += length;
}
closeSync(fd);
const header = Buffer.alloc(24 + 8 * indices.length);
header.write("KWSPARS1");
header.writeBigUInt64LE(BigInt(size), 8);
header.writeUInt32LE(blockSize, 16);
header.writeUInt32LE(indices.length, 20);
indices.forEach((block, i) => header.writeBigUInt64LE(BigInt(block), 24 + 8 * i));
writeFileSync(process.argv[3], gzipSync(Buffer.concat([header, ...blocks]), { level: 9 }));
