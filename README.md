# Silicrab Linux

从零构建（LFS 路线）的 Linux 发行版工程，核心是自研包管理器 **Scrab**。

```bash
scrab install firefox
scrab remove firefox
scrab search editor
scrab info firefox
scrab upgrade
scrab sync
scrab build
scrab repo add official https://repo.silicrab.org/official
```

上面 8 条命令**全部已实现并跑通**，不是接口占位。

## 现在能跑什么

| 部分 | 状态 |
|---|---|
| Scrab 包管理器（Go，静态二进制，零第三方依赖） | 完成，12 个源文件约 4500 行，`go build` / `go vet` / `go test` 全绿 |
| `.scb` / `.scbsrc` / `Scrabuild` / `scrab.toml` / `scrab-index` / 签名 | 完成，格式见 [docs/DESIGN.md](docs/DESIGN.md) |
| install / remove / upgrade / sync / search / info / build / repo 等 16 个子命令 | 完成，e2e 12 项断言全过 |
| LFS 12 阶段构建脚本 + 源码清单 | 框架完成，`LFS_DRY=1` 可回放全部命令；真实编译未跑（本机不是 root，且耗时数小时） |
| 基系统 recipe（bash/coreutils/…60+ 包） | 未做，只有 hello 与 scrab-bin 两个样板 |

一句话：**包管理器是成品，发行版本体是脚手架**。两者用同一条流水线串起来：LFS 阶段 09 起，系统里所有东西都通过 `scrab build` + `scrab install` 落地。

## 30 秒上手

```bash
cd silicrab
go build -C scrab -o ../bin/scrab .     # 编包管理器（需要 Go 1.22+）

./tests/e2e.sh                          # 跑完整端到端演示，12 项断言
```

`e2e.sh` 会做这些事，全程不碰你的系统（用 `--root` 装进 `/tmp`）：

1. 生成 ed25519 仓库密钥
2. 用真实源码（GNU hello 2.12.2）构建 `.scb`，另有两个夹具包
3. 建仓库索引并签名
4. `repo add` + `key trust` + `sync`（含验签）
5. `install hello`，真的把 `/usr/bin/hello` 装出来并执行它
6. `install helloapp`，验证依赖求解自动拉 `libfoo`
7. 拒绝删除被依赖的包；`--cascade` 连带删
8. 发布 `libfoo 1.1` → `upgrade`，验证旧文件清掉、新文件到位、链接改指
9. 篡改 `.scb` → 校验和拦截；篡改索引 → 验签拦截
10. 把 scrab 自己打成包、从仓库装回来（自举）
11. 改一个已装文件 → `scrab check` 报 `modified`，卸载时保留成 `.scbsave`

## 目录

```
scrab/         包管理器源码（Go，纯标准库）
  main.go        命令分发与参数解析
  core.go        依赖求解、事务式安装/升级、卸载
  pkg.go         .scb 打包/解包、manifest
  db.go          本地数据库、仓库索引、ed25519 签名、下载
  config.go      scrab.toml、repo add/remove
  toml.go        自己写的 TOML 读写（无第三方依赖）
  version.go     rpmvercmp 版本比较
  build.go       Scrabuild 执行器
  commands.go    sync/search/info/list/owns/check/verify/mkrepo/keygen
  *_test.go      单元测试

recipes/       示例 recipe：hello（真源码构建）、scrab-bin（自举打包）
lfs/           LFS 构建：00 预检 → 01-06 交叉工具链 → 07 临时系统
               → 08 chroot → 09 成品系统(装 scrab) → 10 内核/GRUB
               → 11 镜像 → run-qemu.sh
tests/         e2e.sh 与夹具 recipe
docs/          DESIGN.md（格式与实现细节）、MANUAL.md（命令手册）
```

## 建发行版

```bash
cd silicrab/lfs
sudo ./build.sh --from 00 --to 07     # 交叉工具链 + 临时系统（数小时，需 root）
sudo ./08-chroot.sh                   # 进 chroot
   /sources/09-final-system.sh        # 装 scrab，开始用包管理器
   /sources/10-kernel-boot.sh         # 内核 + GRUB
exit
sudo ./11-mkrootfs.sh && ./run-qemu.sh  # 出 ext4 镜像并在 QEMU 里开机
```

详细说明见 [lfs/README.md](lfs/README.md)。

## 三个关键设计选择

- **Go 单静态二进制**：进了 LFS 的自举 chroot 立刻能跑，不需要在目标系统里先养一个解释器或运行时。这也让「包管理器自己被打成包」这件事真的成立（e2e 第 10 步）。
- **索引签名而不是包签名**：每个 `.scb` 的 sha256 锚在签过名的 `scrab-index` 里，和 pacman 同路子。少签 N 个文件，安全性不打折。
- **逐包事务 + 备份改名**：覆盖前把旧文件 `rename` 成 `.scrabtxNN`，失败就改回来；数据库写入成功后才删备份。比"直接覆盖"强，比"写日志重放"简单。

## 已知短板

见 [docs/DESIGN.md §12](docs/DESIGN.md)。最要紧的三条：索引是单文件全量、没有跨包全局事务、`scrab build` 没有构建沙箱。


## 能吃别家的包（15 种格式）

`scrab import` / `scrab install` 都接受外来包文件，先转成 `.scb` 再走同一套事务管线：

`.deb` `.rpm` `.pkg.tar.zst`（Arch/Artix/Manjaro）`.apk`（Alpine）`.xbps`（Void）`.xpak`（Gentoo 二进制包）`.txz`/`.tgz`（Slackware）`.tazpkg` `.kpkg` `.drv` `.scm` `.eopkg`（Solus）`.pisi`，`.ebuild` 只读元数据。

```bash
scrab formats
scrab import ./firefox.rpm
scrab install ./firefox.rpm
```

真机验证过的：Alpine `.apk`、Arch `.pkg.tar.zst`、AlmaLinux `.rpm`、Slackware `.txz`、Void `.xbps`，加上转换后装进 root 并跑起来（Slackware 的 `bzip2`）。`.tazpkg/.eopkg/.pisi/.kpkg/.drv/.scm/.xpak` 用按格式规范构造的夹具跑通解析+安装；上游仓库现在大多已不可达，这一点写在 `tests/e2e-formats.sh` 头部。

## 多个源，按名字选

```bash
scrab repo add debian https://mirrors.aliyun.com/debian --type deb --suite bookworm --component main
scrab repo add official https://repo.silicrab.org/official
scrab install python3 --from debian     # 只用这个源
```

每个源必须有唯一名字，`repo list` 会打印 `NAME / TYPE / SUITE / STATE / URL`；`--from` 找不到依赖时会显式回落并打印一行 `note:`，不静默换源。

## 系统组件归本体，不归仓库

libc、bash、coreutils、工具链、内核、init 这些名字，只要来自**外来格式**的包，依赖求解时一律视为「本体自备」：

```
:: provided by Silicrab itself, not imported: libc6
```

显式点名要装就报错，`--allow-protected` 才是逃生舱；`[options] protect_core = false` 可以整机关掉。自有 `.scb`（包括 scrab 自己）不受影响。

## 两句实话

- **包管理器是真成品。** 12 个 Go 源文件、一个静态二进制、零第三方依赖；`.scb` 打包解包、ed25519 验签、依赖求解回填、事务式安装/升级/卸载、六个钩子、文件级 manifest 校验全部真跑过，`tests/e2e.sh` 12 项断言全绿。
- **发行版本体是脚手架。** LFS 12 个阶段脚本齐全、`LFS_DRY=1` 能回放全部命令、22 个源码包已下齐并记录了真实 sha256，但真编译要 root + 几小时，本机（非 root）没跑；成品系统还缺 ~60 个基系统 recipe。

## 没有自己的服务器？直接吃 Ubuntu 的源

`scrab` 支持把 Debian/Ubuntu 官方仓库当成自己的仓库用（`type = "deb"`）。它不去调 `apt`/`dpkg`，自己拉 `InRelease`、用 `gpgv` 验签、按 `Release` 里的 SHA256 校验 `Packages.xz`，再把 `.deb` 就地转成 `.scb` 走同一条安装管线。

```bash
scrab repo add ubuntu https://mirrors.aliyun.com/ubuntu \
    --type deb --suite jammy --component main \
    --keyring /usr/share/keyrings/ubuntu-archive-keyring.gpg
scrab sync          # gpgv 验签 + 6090 个包进索引
scrab install hello # 自动解出 libc6 / libcrypt1 / libgcc-s1 / gcc-12-base
```

实测（`tests/e2e-deb.sh`，19 项断言全绿）：安装后 `chroot /tmp/scrab-deb /usr/bin/hello` 输出 `Hello, world!`；`scrab check` 全绿；`libcrypt1` 的 epoch `1:4.4.27-1` 完整保留；`scrab remove libc6` 被 `required by: hello, libcrypt1, libgcc-s1` 挡住。

**诚实边界：**

- `.deb` 的 maintainer 脚本（postinst 等）**默认真的执行**，见下一节；`--no-foreign-scripts` 可关掉。
- 需要宿主有 `gpgv` 与 `zstd`/`xz`（Ubuntu 22.04 的 deb 是 zstd 压的）。
- 依赖里的 `A | B` 备选只取第一个；`Provides` 虚拟包走简化匹配；不处理 `Multi-Arch`。
- 因此这套是「能装出可跑的二进制并纳入 scrab 数据库」，不是 dpkg 的完整替代。

## 别家的安装脚本是真跑的

`.deb` 的 `postinst`、`.rpm` 的 `%post` 默认会执行，跑在 `chroot` 进目标 root 的环境里，`dpkg`/`dpkg-query`/`update-alternatives`/`dpkg-divert`/`ucf`/`systemctl` 由 scrab 自己实现——查的是 scrab 的数据库，建的是真的 symlink，改的是真的文件。`policy-rc.d` 只在 chroot/测试根里装成 `exit 101`（真机 root=/ 不装，否则用户装包服务永远起不来）。postinst 失败不回滚文件，包标 `degraded`，`scrab check` 会报出来。

不能真跑的时候（非 root，或目标 root 里还没有 `/bin/sh`），不会假装：脚本存着不执行，改用翻译后的 `ldconfig` / `daemon-reload` / `update-alternatives` hook，并打一条说清原因的警告。要彻底关掉：`--no-foreign-scripts`。

### 网络与 TLS

容器运行时只会给一个网卡和一个 DHCP 服务器，所以 0.1 自带 DHCP 客户端（`sx dhcp eth0`，
init 启动时自动跑）：用原始套接字收发 DHCP，ioctl 配地址掩码，netlink 加默认路由，最后把
租约里的 DNS 写进 `/etc/resolv.conf`。没有这一步，容器里就是"有网卡、没地址、没路由"，
`scrab sync https://...` 只会报 `network is unreachable`。

rootfs 里同时带了 CA 证书（`/etc/ssl/certs/ca-certificates.crt`）和一个真实的
`/etc/resolv.conf` 文件（运行时要用它当 bind mount 的目标）。少了这两样，https 源会分别
报 `x509: certificate signed by unknown authority` 和 DNS 解析失败。

## 可启动镜像（0.1 "SiC"）

`image/` 下是一个能真开机的 live 镜像：Linux 6.6（自编，1 MB）+ **我们自己的用户空间 `sx`** + 静态 scrab + 本地仓库。没有 busybox。

两种启动方式，用的是同一个内核和同一个 initramfs：

```bash
cd image
./run-qemu.sh out/bzImage out/silicrab-initramfs.cpio.gz      # 直接喂内核
./build-iso.sh out && qemu-system-x86_64 -cdrom out/silicrab-live-0.1.iso -m 256M -nographic   # 走 GRUB 的 ISO
```

ISO（`silicrab-live-0.1.iso`，13 MB，BIOS + UEFI 可引导）也可以直接丢给 VirtualBox / VMware / `dd` 到 U 盘。

进去后 `scrab install -y suite` 会通过依赖解析装进 `helloapp`，`helloapp` 直接可跑。还没有 libc，所以 demo 包是静态链接的——共享库要等 LFS 线的 glibc。

## 安装到磁盘

live 镜像里带 `install`（真身 `/sbin/silicrab-install`）：全屏向导，选目标（磁盘 / 容器）→ 确认 → 主机名与 root 密码 → 进度 → 完成。整个安装只用这条流水线自己的零件：

1. 写 MBR：单分区，从 LBA 2048 起（前面 1 MB 留给 GRUB 的 second stage），类型 0x83
2. 写引导：`boot.img` 的前 440 字节进 MBR，`core.img` 进 LBA 1——两个二进制来自 ISO 用的同一份 GRUB（`image/build-bootpayload.sh` 在构建时用 `grub-mkimage` 生成，prefix 固定为 `(hd0,msdos1)/boot/grub`）
3. 格式化：调 `sx mkfs.ext2`（自研格式化器，`e2fsck -fn` 在 64M/512M/2G/8G/32G 上零错误）
4. 解包 rootfs 到新分区，写 `/etc/hostname`、`/etc/shadow`、`/etc/fstab`、`/boot/grub/grub.cfg`，把内核拷到 `/boot/bzImage`，`/sbin/init -> /bin/sx`

装完拔掉介质重启即可，不再需要安装盘。自动化与容器装法：

```sh
silicrab-install --auto /dev/sda --hostname silicon --yes
silicrab-install --container /root/silicrab-rootfs      # 给 Droidspaces 用的 rootfs 目录
```

没有做的：自定义分区表、UEFI 引导（GRUB 的 EFI 路径要先有 FAT 分区，目前还没有 FAT 格式化能力）。

## 自己的用户空间：sx

`userland/` 是发行版的用户空间：**一个静态 Go 二进制**，里面是 shell、PID 1 的 init、`mkfs.ext2` 和 59 个命令。0.1 的 `/bin/sh`、`/bin/ls`、`/sbin/init` 全都是指向 `/bin/sx` 的符号链接，busybox 已经被踢出局。

```sh
sx                      # 交互 shell
sx sh -c 'ls / | head'
sx --applets            # 59 个命令：ls cat cp mv rm grep sort find stat ps df …
```

shell 是词法 + 递归下降语法树 + 执行器：引号与转义、`$VAR` `${VAR}` `$?` `$#` `$@` `$(命令替换)`、glob、管道、`<` `>` `>>` `2>` `>&N`、heredoc（`<<EOF` / `<<'EOF'`）、`;` `&&` `||` `&`、变量赋值、`if/elif/else`、`while/until`、`for`、`case`、函数与 `return`、`break/continue`、`shift`、`{ }`/`( )`，内建 `cd exit export unset set pwd echo type umask . source break continue return shift jobs wait read : eval exec`。变量在**运行时**展开（`x=5; echo $x` 得到 5）。还没做：算术 `$(( ))`、`[[ ]]`、`fg/bg`、`trap`。

细节见 `userland/README.md`。
