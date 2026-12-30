# Silicrab Linux —— 可启动镜像（0.1 "SiC"）

这是**能真开机、能真装包、装完能跑**的最小发行版镜像，不是示意图。

- 内核：Linux 6.6，从官方源码编译，`tinyconfig` 基础上只打开启动 shell 所需项（串口控制台、devtmpfs、initramfs、ELF/脚本执行），成品 **1.0 MB**
- 用户空间：`sx`——Silicrab 自己的 shell + coreutils + init，一个静态 Go 二进制（见 `../userland/`），没有 busybox
- 包管理器：`scrab` 0.14.1，**静态链接**（`CGO_ENABLED=0`），自带本地仓库 `official`
- 演示包：`helloapp`（静态 C 程序）+ `suite`（meta 包，`depends = ["helloapp"]`），构建镜像时用 `scrab build` 现场编译

## 跑起来

```bash
./run-qemu.sh bzImage silicrab-initramfs.cpio.gz

# 或者打成一个 GRUB 引导的 ISO，VirtualBox/VMware/U 盘都能用
./build-iso.sh out
qemu-system-x86_64 -cdrom out/silicrab-live-0.1.iso -m 256M -nographic
```

ISO 里就一个 `grub.cfg`、`/boot/bzImage`、`/boot/silicrab-initramfs.cpio.gz`，没有别的东西；它和 `run-qemu.sh` 跑的是同一套用户空间。

约 1 秒进 shell，`Ctrl-A` 再 `X` 退出。实测会话（QEMU，256 MB 内存）：

```
silicrab:/# scrab search hello
official/helloapp            1.0-1   Static demo program that runs inside the Silicrab live image
official/suite               1.0-1   Meta package: pulls helloapp, demonstrates dependency solving

silicrab:/# scrab install -y suite
:: downloading helloapp-1.0-1.scb from official
:: downloading suite-1.0-1.scb from official
Packages (2):
  helloapp 1.0-1
  suite 1.0-1
:: installing helloapp 1.0-1
:: installing suite 1.0-1
:: transaction finished: 2 package(s)

silicrab:/# helloapp
Hello from Silicrab Linux -- Silicon + Carbon = SiC
kernel: Linux 6.6.0 x86_64
this binary was installed by scrab, and it is statically linked

silicrab:/# scrab list --installed
NAME        VERSION   REASON       SIZE
helloapp    1.0-1     dependency   879.3 KiB
suite       1.0-1     explicit     0 B

silicrab:/# scrab check
:: all installed files match the database
```

`suite` 是元包，装它会把 `helloapp` 当依赖拉进来，`REASON` 列分别标 `explicit` / `dependency`——依赖求解、事务安装、manifest 校验都在真机上跑通了。

## 现在还没有什么（诚实清单）

- **没有 libc**：镜像里没有 glibc/musl，所以只能跑静态二进制。`/usr/lib/libfoo.so.1` 那种共享库方案要等 LFS 那条线把 glibc 编出来，这版的 demo 包故意做成 `-static`，README 里写清楚原因，不拿宿主 glibc 混进去充数。
- **没有磁盘、没有 init 系统、没有网络栈服务**：纯 initramfs live 环境，重启即复原。
- **不是完整桌面发行版**：完整 Silicrab（glibc + gcc + 可写根 + scrab 自举 + 内核模块）还在 LFS 构建线上跑，这版先把「开机 → 包管理器可用 → 装包能跑」这条路走通，能给你摸。

## 自己重建

```bash
sudo apt install cpio gcc make flex bison bc libelf-dev
../userland/build.sh          # 先出 sx-linux-amd64 / sx-linux-arm64
# 内核（约 5 分钟，2 核）
tar xf linux-6.6.tar.xz && cd linux-6.6
../kernel-config.sh . && make -j2 bzImage
# 镜像
../build-image.sh out
../run-qemu.sh ../linux-6.6/arch/x86/boot/bzImage out/silicrab-initramfs.cpio.gz
```

## 和 Ubuntu 的关系

镜像里没有一行 Ubuntu 用户空间代码：`sx` 是自己写的 shell/coreutils，scrab 是自己的 Go 二进制，`helloapp`/`suite` 是本地 recipe 现场编译的，内核是 kernel.org 的 linux-6.6 用本项目配置编的。唯一复用的系统组件是宿主编译器（构建期用），发行版运行时零依赖。

## 容器 rootfs（Droidspaces / chroot 用）

`build-rootfs.sh` 从同一套 `sx` + scrab + 本地仓库打一个**容器 rootfs**（顶层就是 /bin /sbin /etc /usr，不是 initramfs），可以直接给 Droidspaces、proot、chroot 当 rootfs 装：

```bash
./build-rootfs.sh out
# 得到 out/silicrab-rootfs-0.1.tar.xz
```

交叉给手机（aarch64）打：

```bash
ARCH=arm64 SX=$PWD/bin/sx-linux-arm64 SCRAB=/path/to/arm64/scrab ./build-rootfs.sh out
```

进去以后 `scrab sync` / `scrab install -y suite` 都照常工作，`/bin/sh`、`/bin/ls` 是 `sx` 的符号链接。`/sbin/init` 就是 `sx init`：挂 /proc /sys /dev、设主机名、`scrab sync`、把控制台交给 `sx sh`；没有控制台时就 sleep 住当 PID 1（否则运行时会判 "failed to boot"）。

注意这个 rootfs 里只有静态的 `sx`/`scrab`，**还没有 libc**，所以只能跑静态二进制；glibc 那条线走 `lfs/`。
