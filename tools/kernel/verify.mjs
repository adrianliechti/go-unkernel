// Check a bundle, that its memory has addresses of as many bits as it should,
// and that it is for one CPU or for several: node verify.mjs roomette.wasm 64 several
import { readFileSync } from "node:fs";

const bytes = readFileSync(process.argv[2]);
const wasm = new WebAssembly.Module(bytes);

// memoryFlags reads the limits of the memory that the module imports: 2 if
// instances share it, 4 if its addresses have 64 bits.
function memoryFlags(b) {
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
                return limits();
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
const flags = memoryFlags(bytes), bits = flags & 4 ? 64 : 32, several = process.argv[4] === "several";
if (!["one", "several"].includes(process.argv[4])) {
    throw new Error("for how many CPUs: one or several");
}
if (bits !== Number(process.argv[3])) {
    throw new Error(`a memory with addresses of ${bits} bits, not of ${process.argv[3]}`);
}
// A kernel for several CPUs has a memory that its instances share, one per CPU.
if (!!(flags & 2) !== several) {
    throw new Error(`a kernel for ${flags & 2 ? "several CPUs" : "one CPU"}, not for ${process.argv[4]}`);
}
const imports = WebAssembly.Module.imports(wasm);
const cpus = several ? ["wasm_cpu_count", "wasm_cpu_start", "wasm_stack_drop", "wasm_init_flag"] : [];
for (const name of ["cpu_run", "cpu_x64_run", "cpu_x64_isa_supported", "cpu_x64_set_isa", "cpu_x64_load_segment", "cpu_flush", "cpu_clear", "cpu_set_isa", ...cpus]) {
    if (!imports.some(i => i.module === "roomette" && i.name === name && i.kind === "function")) {
        throw new Error(`missing Go host import ${name}`);
    }
}
if (imports.some(i => i.name.startsWith("kw_host_jit_")) ||
    WebAssembly.Module.exports(wasm).some(e => e.name === "kw_debug_run_ref") ||
    WebAssembly.Module.customSections(wasm, "unkernel.kernel.smp.kwpatch").length) {
    throw new Error("unexpected embedded emulator or code to patch per CPU");
}
const exported = WebAssembly.Module.exports(wasm).map(e => e.name).sort().join(" ");
const expected = several
    ? "__wasm_init_memory_flag _start crc32c kw_abi_version kw_irq_word kw_secondary_entry ret_from_fork wasm_host_irqs"
    : "_start crc32c kw_abi_version ret_from_fork wasm_host_irqs";
if (exported !== expected) {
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
