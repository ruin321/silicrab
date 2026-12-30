#!/bin/bash
# Configure a minimal Linux 6.6 for the Silicrab live image.
# Start from tinyconfig (nothing), then switch on exactly what PID 1 + a shell
# on ttyS0 + an initramfs need. Anything not listed here stays off, which is why
# the image builds and boots in seconds.
set -euo pipefail
cd "${1:?usage: kernel-config.sh <linux-source-dir>}"

make tinyconfig
scripts/config --enable 64BIT
scripts/config --enable X86_64
scripts/config --enable PRINTK
scripts/config --enable TTY
scripts/config --enable VT
scripts/config --enable UNIX98_PTYS
scripts/config --enable SERIAL_8250
scripts/config --enable SERIAL_8250_CONSOLE
scripts/config --enable SERIAL_8250_PNP
scripts/config --enable LEGACY_PTYS
scripts/config --enable DEVTMPFS
scripts/config --enable DEVTMPFS_MOUNT
scripts/config --enable TMPFS
scripts/config --enable PROC_FS
scripts/config --enable SYSFS
scripts/config --enable BLK_DEV_INITRD
scripts/config --enable RD_GZIP
scripts/config --enable BINFMT_ELF
scripts/config --enable BINFMT_SCRIPT
scripts/config --enable MULTIUSER
scripts/config --enable FUTEX
scripts/config --enable EPOLL
scripts/config --enable SIGNALFD
scripts/config --enable TIMERFD
scripts/config --enable EVENTFD
scripts/config --enable SHMEM
scripts/config --enable ELF_CORE
scripts/config --enable PROC_SYSCTL
scripts/config --enable MODULES 2>/dev/null || true
scripts/config --disable MODULES
scripts/config --enable KALLSYMS
scripts/config --enable JUMP_LABEL
scripts/config --enable CRC32 2>/dev/null || true
make olddefconfig
