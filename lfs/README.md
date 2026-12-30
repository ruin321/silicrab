# Silicrab Linux —— 从零构建

这一步按 LFS（Linux From Scratch）的路子走：先编一套只认 `x86_64-silicrab-linux-gnu` 的交叉工具链，再编一个临时系统，chroot 进去后编成品系统。区别在于**从阶段 09 开始，系统里的一切都由 `scrab` 装**，而不是继续手敲 `configure && make install`。

## 阶段表

| 脚本 | 做什么 | 需要 root | 大致耗时 |
|---|---|---|---|
| `00-preflight.sh` | 检查宿主工具链与磁盘，铺 `$LFS` 目录树，建 `silicrab` 用户 | 是 | 秒 |
| `01-binutils-pass1.sh` | 交叉 binutils → `$LFS/tools` | 是 | 3–5 分 |
| `02-gcc-pass1.sh` | 交叉 gcc（`--without-headers --with-newlib`），修 `limits.h` | 是 | 20–40 分 |
| `03-linux-api-headers.sh` | 内核 UAPI 头文件 → `$LFS/usr/include` | 是 | 1 分 |
| `04-glibc.sh` | 交叉编译 glibc，含「编译一个 hello 验证工具链」自检 | 是 | 10–20 分 |
| `05-libstdcxx.sh` | 目标平台 libstdc++ | 是 | 5–10 分 |
| `06-gcc-pass2.sh` | 完整交叉 gcc（共享、带 libgcc） | 是 | 30–60 分 |
| `07-temp-tools.sh` | 15 个临时工具：m4 ncurses bash coreutils diffutils file findutils gawk grep gzip make patch sed tar xz | 是 | 30–50 分 |
| `08-chroot.sh` | 补齐 `/etc`、虚拟文件系统，`chroot` 进新系统 | 是 | 秒 |
| `09-final-system.sh` | **撤掉 `/tools`，装 scrab，用 scrab 装第一个包** | 否（在 chroot 里） | 分 |
| `10-kernel-boot.sh` | 内核（defconfig + virtio/ext4/serial）、模块、`/etc/fstab`、GRUB 指引 | 否（在 chroot 里） | 20–40 分 |
| `11-mkrootfs.sh` | 打 `rootfs.tar.gz` 和可引导的 `silicrab.img`（ext4） | 是 | 1–3 分 |
| `run-qemu.sh` | 串口 headless 启动镜像 | — | — |

宿主要求：Linux、root、≥ 6 GiB 空闲、`build-essential bison gawk texinfo python3`、`/bin/sh` 可用。22 个源码包共约 400 MiB。

## 跑法

```bash
cd silicrab/lfs

./get-sources.sh                  # 下 22 个源码包并生成真实 sources.sha256
sudo ./build.sh --from 00 --to 07 # 工具链 + 临时系统
sudo ./08-chroot.sh               # 进 chroot

# ---- 以下在 chroot 里，/ 就是新系统 ----
/sources/09-final-system.sh
/sources/10-kernel-boot.sh
exit

# ---- 回到宿主 ----
sudo ./11-mkrootfs.sh
./run-qemu.sh
```

想从某一阶段接上：`sudo ./build.sh --from 04`。只想到临时系统为止：`--to 07`。

## 不跑真编译也能校验

整个流水线支持 `LFS_DRY=1`：所有外部命令只打印、不执行，`cd` 变成 no-op，源码 tarball 仍然会**真校验 sha256**。所以可以一条命令回放全部 12 阶段的完整命令序列、确认清单没断档，而不必等几小时：

```bash
LFS_DRY=1 LFS=/tmp/silicrab ./build.sh --from 00 --to 07
```

`bash -n` 全部脚本语法检查也通过了。

## 源码完整性

`get-sources.sh` 不写死任何摘要值：它把每个 tarball 真下下来，用 `sha256sum` 算完写进 `sources.sha256`。`env.sh` 里的 `src` 函数在每次取用时都对照这个文件校验，不符就 `die`。GNU/kernel.org 会限流，脚本内置阿里云 / 清华 / 中科大镜像回退，可以反复重跑补齐缺口。

## 阶段 09 之后为什么用 scrab

临时系统里的 `configure && make install` 有两个问题：装了什么没人知道，卸载/升级无从下手。所以 chroot 一进去就先把静态的 `scrab` 二进制铺到 `/usr/bin/scrab`（脚本从 `/sources/scrab` 取），写 `/etc/scrab/scrab.toml`，然后用它装第一个包做闭环验证：

```
:: building a package with scrab (self-test)
:: installing hello 2.12.2-1
:: running post_install hook for hello
hello installed: hello (GNU Hello) 2.12.2
```

从那以后，唯一正确的装包方式就是 `scrab build <recipe>` + `scrab install`。

## 还差什么

成品系统需要 ~60 个基系统包（bash、coreutils、util-linux、e2fsprogs、shadow、openssl、python3 …），目前只有 `hello` 和 `scrab-bin` 两个 recipe 样板。每个新包的工作量就是：照着 `recipes/hello/` 写一个 `scrab.toml` + `Scrabuild`。

优先级建议：
1. `bash` `coreutils` `util-linux` `e2fsprogs` `kmod`（能开机、能挂载）
2. `shadow` `pam` `openssl` `curl`（能登录、能联网）
3. `pkgconf` `python3` `git` `vim`（能自己继续造包）

实际编译过程中大概率要给若干包加补丁（gcc/glibc 与新版内核的兼容、`sed` 的 `--disable-nls` 等），这些补丁按 LFS 手册放进对应 recipe 的 `startdir`，`Scrabuild` 里 `patch -Np1 -i` 即可。
