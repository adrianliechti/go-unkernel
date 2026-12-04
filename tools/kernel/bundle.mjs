// Append the boot files to the freshly linked kernel as Wasm custom sections:
// node bundle.mjs vmlinux.wasm roomette.wasm
import { readFileSync, writeFileSync } from "node:fs";
import { forEngine } from "./memory.mjs";

function uleb(value) {
    const bytes = [];
    do {
        const byte = value % 128;
        value = Math.floor(value / 128);
        bytes.push(value ? byte | 128 : byte);
    } while (value);
    return Buffer.from(bytes);
}

const kernel = readFileSync(process.argv[2]);
const module = new WebAssembly.Module(forEngine(kernel));
const parts = [kernel];
const files = [
    ["roomette.guest_arches", Buffer.from("arm64 amd64")],
    ["roomette.initrd", readFileSync("base.cpio")],
    ["roomette.cmdline", Buffer.from("console=hvc0 rdinit=/init")],
    ["roomette.datadisk", readFileSync("datadisk.gz")],
];
for (const [name, data] of files) {
    if (!data.length || WebAssembly.Module.customSections(module, name).length) {
        throw new Error(`empty or duplicate boot section ${name}`);
    }
    const label = Buffer.from(name);
    const length = uleb(label.length);
    parts.push(Buffer.from([0]), uleb(length.length + label.length + data.length), length, label, data);
}
writeFileSync(process.argv[3], Buffer.concat(parts));
