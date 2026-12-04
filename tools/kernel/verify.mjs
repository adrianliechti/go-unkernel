// Check a bundle, and that its memory has addresses of as many bits as it
// should: node verify.mjs roomette.wasm 64
import { readFileSync } from "node:fs";

const bytes = readFileSync(process.argv[2]);
const wasm = new WebAssembly.Module(bytes);

// memoryBits reads the limits of the memory that the module imports.
function memoryBits(b) {
    let p = 8;
    const uleb = () => {
        let v = 0, shift = 1, byte;
        do {
            byte = b[p++];
            v += (byte & 127) * shift;
            shift *= 128;
        } while (byte & 128);
        return v;
    };
    const name = () => {
        const length = uleb();
        p += length;
    };
    const limits = () => {
        const flags = b[p++];
        uleb();
        if (flags & 1) uleb();
        return flags;
    };
    while (p < b.length) {
        const id = b[p++], end = uleb() + p;
        if (id !== 2) {
            p = end;
            continue;
        }
        for (let n = uleb(); n > 0; n--) {
            name();
            name();
            const kind = b[p++];
            if (kind === 0 || kind === 4) {
                if (kind === 4) p++;
                uleb();
            } else if (kind === 1) {
                p++;
                limits();
            } else if (kind === 2) {
                return limits() & 4 ? 64 : 32;
            } else if (kind === 3) {
                p += 2;
            } else {
                throw new Error(`unknown kind of import ${kind}`);
            }
        }
        break;
    }
    throw new Error("the kernel imports no memory");
}
if (memoryBits(bytes) !== Number(process.argv[3])) {
    throw new Error(`a memory with addresses of ${memoryBits(bytes)} bits, not of ${process.argv[3]}`);
}
const imports = WebAssembly.Module.imports(wasm);
for (const name of ["cpu_run", "cpu_x64_run", "cpu_x64_isa_supported", "cpu_x64_set_isa", "cpu_x64_load_segment", "cpu_flush", "cpu_clear", "cpu_set_isa"]) {
    if (!imports.some(i => i.module === "roomette" && i.name === name && i.kind === "function")) {
        throw new Error(`missing Go host import ${name}`);
    }
}
if (imports.some(i => i.name.startsWith("kw_host_jit_")) ||
    WebAssembly.Module.exports(wasm).some(e => e.name === "kw_debug_run_ref") ||
    WebAssembly.Module.customSections(wasm, "unkernel.kernel.smp.kwpatch").length) {
    throw new Error("unexpected embedded emulator or SMP kernel");
}
const exported = WebAssembly.Module.exports(wasm).map(e => e.name).sort().join(" ");
if (exported !== "_start crc32c kw_abi_version ret_from_fork wasm_host_irqs") {
    throw new Error(`unexpected kernel exports: ${exported}`);
}
if (imports.some(i => i.name.startsWith("wasm_driver_fb_") || i.name.startsWith("wasm_driver_virtio_"))) {
    throw new Error("unexpected framebuffer or virtio display import in the headless kernel");
}
if (WebAssembly.Module.customSections(wasm, ".modinfo").length) {
    throw new Error("unstripped built-in module metadata in the boot image");
}
for (const name of ["roomette.initrd", "roomette.datadisk", "roomette.cmdline"]) {
    const sections = WebAssembly.Module.customSections(wasm, name);
    if (sections.length !== 1 || !sections[0].byteLength) throw new Error(`missing ${name}`);
}
