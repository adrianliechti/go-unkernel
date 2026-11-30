import { readFileSync } from "node:fs";

const wasm = new WebAssembly.Module(readFileSync(process.argv[2]));
const imports = WebAssembly.Module.imports(wasm);
for (const name of ["cpu_run", "cpu_flush", "cpu_clear", "cpu_set_isa"]) {
    if (!imports.some(i => i.module === "unkernel" && i.name === name && i.kind === "function")) {
        throw new Error(`missing Go host import ${name}`);
    }
}
if (imports.some(i => i.name.startsWith("kw_host_jit_")) ||
    WebAssembly.Module.exports(wasm).some(e => e.name === "kw_debug_run_ref") ||
    WebAssembly.Module.customSections(wasm, "unkernel.kernel.smp.kwpatch").length) {
    throw new Error("unexpected embedded emulator or SMP kernel");
}
for (const name of ["unkernel.initrd", "unkernel.datadisk", "unkernel.cmdline"]) {
    const sections = WebAssembly.Module.customSections(wasm, name);
    if (sections.length !== 1 || !sections[0].byteLength) throw new Error(`missing ${name}`);
}
