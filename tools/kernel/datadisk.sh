#!/bin/sh
set -eu
export MKE2FS_CONFIG=/build/mke2fs.conf SOURCE_DATE_EPOCH=1767225600 E2FSPROGS_FAKE_TIME=1767225600
truncate -s 4G data.ext4
mke2fs -q -F -t ext4 -b 4096 -L kwdata -U 6b776461-7461-4000-8000-000000000001 -m 0 -J size=8 \
    -E hash_seed=6b776461-7461-4000-8000-000000000002,lazy_itable_init=0,lazy_journal_init=0,root_owner=0:0,orphan_file_size=32K data.ext4
# mke2fs records the signedness of char on the machine that runs it as the
# way directory names hash; the template says unsigned on any build host, in
# the superblock and its copies.
printf 'ssv flags 2\nclose -a\n' | debugfs -w -f - data.ext4
e2fsck -fn data.ext4
node sparse.mjs data.ext4 datadisk.gz
rm data.ext4
