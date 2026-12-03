"""Write a directory tree as a newc cpio archive for the kernel's initramfs.

usage: mkcpio.py DIR OUT [PATH:c|b:MAJOR:MINOR:MODE ...]

The archive depends on nothing but the tree: entries in name order, a
directory before what it holds, owner 0:0, time 0 and inode numbers in that
order. Each extra argument adds a device node (MODE in octal) at the end.
"""
import os
import stat
import sys


def header(ino, mode, nlink, size, name, rdev=(0, 0)):
    fields = (ino, mode, 0, 0, nlink, 0, size, 0, 0, rdev[0], rdev[1], len(name) + 1, 0)
    return b"070701" + b"".join(b"%08x" % f for f in fields) + name.encode() + b"\0"


def pad(b):
    return b + b"\0" * (-len(b) % 4)


def walk(top, rel=""):
    for entry in sorted(os.scandir(os.path.join(top, rel) if rel else top), key=lambda e: e.name):
        path = rel + "/" + entry.name if rel else entry.name
        yield path, entry
        if entry.is_dir(follow_symlinks=False):
            yield from walk(top, path)


def main():
    top, out, *nodes = sys.argv[1:]
    parts = []
    ino = 0
    for path, entry in walk(top):
        ino += 1
        st = entry.stat(follow_symlinks=False)
        mode = stat.S_IMODE(st.st_mode)
        if entry.is_symlink():
            data = os.readlink(entry.path).encode()
            parts += [pad(header(ino, stat.S_IFLNK | 0o777, 1, len(data), path)), pad(data)]
        elif entry.is_dir(follow_symlinks=False):
            parts.append(pad(header(ino, stat.S_IFDIR | mode, 2, 0, path)))
        elif entry.is_file(follow_symlinks=False):
            data = open(entry.path, "rb").read()
            parts += [pad(header(ino, stat.S_IFREG | mode, 1, len(data), path)), pad(data)]
        else:
            sys.exit(f"mkcpio: {path}: not a file, directory or link")
    for node in nodes:
        path, kind, major, minor, mode = node.split(":")
        ino += 1
        kind = {"c": stat.S_IFCHR, "b": stat.S_IFBLK}[kind]
        parts.append(pad(header(ino, kind | int(mode, 8), 1, 0, path, (int(major), int(minor)))))
    parts.append(pad(header(0, 0, 1, 0, "TRAILER!!!")))
    with open(out, "wb") as f:
        f.write(b"".join(parts))


if __name__ == "__main__":
    main()
