#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 Pooya Parsa <pooya@pi0.io>
# Stage the boot filesystem from this checkout. Kernel and userland build separately.
set -euo pipefail
. guest/install-tree.sh
umask 022
out=/build/initramfs
stage=$out/root
mkdir -p "$stage/bin"
install -m 755 /opt/guest/busybox.static "$stage/bin/busybox"
python3 -I - "$stage/bin/busybox" > "$out/applets" <<'EOF'
import re, sys
b = open(sys.argv[1], "rb").read()
i = b.find(b"\0[\0[[\0")
if i < 0 or b.find(b"\0[\0[[\0", i + 1) >= 0:
    sys.exit("busybox: no unique applet name table")
names, j = [], i + 1
while True:
    k = b.index(b"\0", j)
    n = b[j:k].decode("ascii", "replace")
    if not re.fullmatch(r"[][a-z0-9_.-]+", n):
        break
    names.append(n)
    j = k + 1
if names != sorted(names):
    sys.exit("busybox: the applet names are not sorted")
print("\n".join(names))
EOF
for a in sh mount umount pivot_root chroot dd tr init sed awk mountpoint udhcpc ip du sysctl hostname kill sleep head printf uname poweroff reboot halt; do
	grep -qx "$a" "$out/applets" || { echo "base: busybox has no $a applet" >&2; exit 1; }
done
while read -r a; do ln -s busybox "$stage/bin/$a"; done < "$out/applets"
rm "$out/applets"

# Mount points and the directories /init uses.
mkdir -p "$stage"/{dev,proc,sys,run,tmp,data,mnt,root,etc,kw/distro,kw/tmp,kw/lib,usr/bin,usr/sbin,usr/lib}
chmod 1777 "$stage/tmp"
install_tree guest/base/initramfs "$stage"
printf '%s\n' 'root:x:0:0:root:/root:/bin/sh' > "$stage/etc/passwd"
printf '%s\n' 'root:x:0:' 'tty:x:5:' > "$stage/etc/group"
echo hvc0 > "$stage/etc/securetty"


layer="$stage/kw/layer"
# /init accepts a distro init supplied in the boot layer by the host.
mkdir -p "$layer"/{data,etc/profile.d,usr/bin,usr/sbin,usr/local/sbin,usr/lib/kw/bin}
bash guest/programs.sh
install -m 755 programs/kwbox "$layer/usr/bin/kwbox"
ln -s /kw/layer/usr/bin/kwbox "$stage/usr/bin/kwbox"
ln -s ../../bin/kwbox "$layer/usr/lib/kw/kwwasi"
install_tree guest/base/rootfs "$layer"
mkdir -p "$layer/usr/share/licenses/roomette"
install -m 644 guest/licenses/* "$layer/usr/share/licenses/roomette/"
for app in bun bunx claude fx node npm npx opencode uv uvx; do
    ln -s ../shim "$layer/usr/lib/kw/bin/$app"
done
ln -s /kw/layer/usr/sbin/kw-overlay "$stage/usr/sbin/kw-overlay"
ln -s /kw/layer/usr/lib/kw "$stage/usr/lib/kw"
find "$stage" -type d -exec chmod go+rx {} +
chmod 700 "$stage/root"

# The base's id (a hash of the tree: names, modes, links, contents).
id=$(tar -C "$stage" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf - . | sha256sum | cut -c1-16)
echo "base-$id" > "$layer/usr/lib/kw-base"
echo "base id: base-$id"

python3 guest/tools/mkcpio.py "$stage" /build/base.cpio --node dev/console:c:5:1:600 --node dev/null:c:1:3:666
