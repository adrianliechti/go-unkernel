import { readFileSync } from "node:fs";

const wasm = new WebAssembly.Module(readFileSync(process.argv[2]));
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
