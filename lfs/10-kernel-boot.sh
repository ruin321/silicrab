#!/bin/bash
# lfs/10-kernel-boot.sh -- build the kernel for the new system and make the
# image bootable. Run inside the chroot.
set -euo pipefail

echo "============================================================"
echo "  Silicrab Linux -- 10 kernel + bootloader"
echo "============================================================"

cd /sources
if [ ! -d linux-6.10.5 ]; then
	tar -xf linux-6.10.5.tar.xz
fi
cd linux-6.10.5

echo ":: make defconfig, then enable what a VM needs"
make defconfig
./scripts/config -e EXT4_FS -e EXT4_USE_FOR_EXT2 \
	-e DEVTMPFS -e DEVTMPFS_MOUNT \
	-e VIRTIO -e VIRTIO_PCI -e VIRTIO_BLK -e VIRTIO_NET -e VIRTIO_CONSOLE \
	-e SERIAL_8250 -e SERIAL_8250_CONSOLE -e TMPFS -e PROC_FS -e SYSFS
make olddefconfig

echo ":: compiling"
make -j"$(nproc)"

echo ":: installing modules and kernel image"
make modules_install
mkdir -p /boot
cp -v arch/x86/boot/bzImage /boot/vmlinuz-silicrab
cp -v System.map /boot/System.map-silicrab
cp -v .config /boot/config-silicrab

echo ":: writing /etc/fstab"
cat > /etc/fstab <<'EOF'
# file system  mount-point  type   options          dump  fsck
/dev/sda1      /            ext4   defaults         1     1
proc           /proc        proc   defaults         0     0
sysfs          /sys         sysfs  defaults         0     0
devpts         /dev/pts     devpts gid=5,mode=620   0     0
tmpfs          /tmp         tmpfs  defaults         0     0
EOF

echo ":: grub (run on the mounted image, see lfs/11-mkrootfs.sh)"
cat <<'EOF'
Inside the image root, once the ext4 filesystem is mounted at /mnt:
  grub-install --target=i386-pc --boot-directory=/mnt/boot /dev/loop0
  cat > /mnt/boot/grub/grub.cfg <<"CFG"
  set default=0
  set timeout=3
  menuentry "Silicrab Linux" {
      linux /boot/vmlinuz-silicrab root=/dev/sda1 rw quiet console=ttyS0
  }
  CFG
EOF
