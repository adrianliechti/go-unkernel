// What a kernel's module says of the memory that it imports, and the module
// as node's own WebAssembly engine takes it.

function uleb(value) {
    const bytes = [];
    do {
        const byte = value % 128;
        value = Math.floor(value / 128);
        bytes.push(value ? byte | 128 : byte);
    } while (value);
    return Buffer.from(bytes);
}

// memory reads the limits of the memory that the module imports. Of the
// flags, 1 says that it has a most, 2 that instances share it, and 4 that
// its addresses have 64 bits; least and most are in pages of 64 KiB. The
// rest says where the import section and the most are in the module.
export function memory(b) {
    let p = 8;
    const number = () => {
        let v = 0, shift = 1, byte;
        do {
            byte = b[p++];
            v += (byte & 127) * shift;
            shift *= 128;
        } while (byte & 128);
        return v;
    };
    const name = () => {
        const length = number();
        p += length;
    };
    while (p < b.length) {
        const section = p, id = b[p++], size = number(), body = p, end = body + size;
        if (id !== 2) {
            p = end;
            continue;
        }
        for (let n = number(); n > 0; n--) {
            name();
            name();
            const kind = b[p++];
            if (kind === 0 || kind === 4) {
                if (kind === 4) p++;
                number();
            } else if (kind === 1) {
                p++;
                const flags = b[p++];
                number();
                if (flags & 1) number();
            } else if (kind === 2) {
                const flags = b[p++], least = number(), mostAt = p;
                const most = flags & 1 ? number() : undefined;
                return { flags, least, most, section, body, end, mostAt, mostEnd: p };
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

// engineMost is the most pages that node's engine takes a memory with 64-bit
// addresses to declare: 16 GiB.
const engineMost = 1 << 18;

// forEngine returns the module for node's engine to read: the same module,
// with no more memory declared than the engine takes. Roomette's own
// compiler gives the kernel what it really declares.
export function forEngine(b) {
    const m = memory(b);
    if (!(m.flags & 4) || !(m.flags & 1) || m.most <= engineMost) {
        return b;
    }
    const body = Buffer.concat([b.subarray(m.body, m.mostAt), uleb(engineMost), b.subarray(m.mostEnd, m.end)]);
    return Buffer.concat([b.subarray(0, m.section), Buffer.from([2]), uleb(body.length), body, b.subarray(m.end)]);
}
