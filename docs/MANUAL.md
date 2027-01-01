# Scrab 命令手册

`scrab` 是 Silicrab Linux 的包管理器。所有命令都以 `scrab <命令>` 形式调用，全局选项可放在任意位置。

## 你要求的那 8 条命令

```bash
scrab install firefox                 # 装包，自动拉依赖
scrab remove firefox                  # 卸载，反查依赖时拒绝直接删
scrab search editor                   # 按名字/描述/provides 搜
scrab info firefox                    # 看详情 + 本机安装状态
scrab upgrade                         # 全系统升级
scrab sync                            # 拉取并验签仓库索引
scrab build                           # 从 Scrabuild recipe 出包
scrab repo add official https://repo.silicrab.org/official
```

全部可用，行为和下面写的一致。

## 全局选项

| 选项 | 作用 |
|---|---|
| `--root <dir>` | 在另一个根下操作（测试、装到镜像、装到 U 盘） |
| `--config <file>` | 指定 scrab.toml |
| `-y, --noconfirm` | 不问确认 |
| `--no-scripts` | 不跑包的钩子脚本 |
| `--force` | 版本相同也重装、允许降级 |
| `--asdeps` | 把装的东西标成「依赖」而非「用户显式安装」 |
| `--cascade` | 卸载时连带删掉依赖它的包 |
| `--nosave` / `--purge` | 卸载时不要保留被改过的文件（`.scbsave`） |
| `-v, --verbose` | 更啰嗦 |
| `-V, --version` | 版本号 |

## 仓库

```bash
scrab repo add official https://repo.silicrab.org/official
scrab repo add local file:///srv/scrab-repo/official
scrab repo list
scrab repo remove official
```

`repo add` 是**文本级插入** `[[repo]]` 段，配置文件里的注释和手写内容不会被重排。仓库顺序 = 搜索优先级（版本相同时先出现的赢）。

## 信任锚与签名

```bash
scrab keygen --outdir ./keys          # 生成 ed25519 私钥/公钥
# 发行方：把 public key 放到仓库里
scrab mkrepo ./srv/scrab-repo/official --name official --sign ./keys/scrab.key
# 用户方：信任这个仓库的公钥
scrab key trust official ./keys/scrab.pub
scrab sync
```

`sync` 时若索引没签名、签名不符、或本机没装信任锚，都会拒绝并把原因打出来：

```
error: official: cannot fetch scrab-index.sig: ... (disable with require_signature = false)
error: signature verification FAILED for scrab-index (key 4a390075dfb4cb22)
error: repository "official" has no trusted key in /etc/scrab/trusted.d;
       run: scrab key trust official <public-key-file>
```

## 查询

```bash
scrab search editor          # 多个关键词是 AND
scrab info hello             # 详情
scrab list --installed       # 已装列表
scrab list --repo            # 仓库可用列表
scrab list --upgrades        # 有更新的包
scrab owns /usr/bin/hello    # 这个文件是谁装的
scrab check                  # 已装文件是否被改/丢失（backup 文件豁免）
scrab verify                 # 重算缓存里 .scb 的载荷校验和
```

`info` 的输出：

```
Name           : hello
Repository     : official
Version        : 2.12.2-1
Architecture   : x86_64
Description    : GNU Hello, the classic 'hello world' program of the GNU project
URL            : https://www.gnu.org/software/hello/
Licenses       : GPL-3.0-or-later
Download size  : 165.0 KiB
Installed size : 442.0 KiB
SHA256         : b281b202...
Filename       : hello-2.12.2-1.scb
Status         : installed 2.12.2-1 (explicit, since 2026-12-29T19:12:34Z)
Files          : 50
```

## 安装

```bash
scrab install hello
scrab install helloapp --noconfirm      # 会自动把 libfoo 当依赖装上
scrab install ./hello-2.12.2-1.scb      # 也可以直接装本地 .scb
scrab install hello --force             # 同版本重装
```

流程：求解 → 下载 → 验签+校验和 → 冲突检查 → 打印摘要 → 事务式写入 → 跑钩子 → 写数据库。

```
Packages (2):
  libfoo 1.0-1
  helloapp 1.0-1

Total download size : 6.0 KiB
Total installed size: 30.7 KiB

:: installing libfoo 1.0-1
:: installing helloapp 1.0-1
:: transaction finished: 2 package(s)
```

依赖标记成 `dependency`，你点名的标 `explicit`，`scrab list` 里能看出来。

## 卸载

```bash
scrab remove hello
scrab remove libfoo            # 被 helloapp 依赖 → 拒绝
scrab remove libfoo --cascade  # 连带删 helloapp
scrab remove hello --purge     # 改过的文件也不保留
```

- 有别的包依赖它时，默认拒绝并列出依赖者：`error: libfoo is required by: helloapp (use --cascade to remove them too)`
- 被本地改过的文件（sha256 和 manifest 不符）默认改名成 `<file>.scbsave` 而不是删掉，并给出 warning。
- 卸载后会向上剪掉空目录，不会剪到根。

## 升级

```bash
scrab upgrade            # 全系统升级
scrab upgrade --check    # 只看有没有得升
```

```
NAME                     INSTALLED        AVAILABLE
libfoo                   1.0-1            1.1-1

1 upgrade(s) available
```

升级会删掉旧版本独有的文件（e2e 里验证过 `libfoo.so.1.0` 被清掉、`foo2.h` 被加上、`libfoo.so.1` 符号链接指向 1.1）。

## 构建

```bash
scrab build recipes/hello                 # 产出 hello-2.12.2-1.scb
scrab build recipes/hello --outdir /tmp   # 指定输出目录
scrab build recipes/hello --install       # 构建完直接装
scrab build pkg.scbsrc                    # 从源码包构建
scrab build --sign ./keys/scrab.key       # 顺带给 .scb 签名（可选）
```

```
:: building hello 2.12.2-1
:: phase prepare
:: phase build
:: phase package
:: built /var/cache/scrab/build/out/hello-2.12.2-1.scb
  sha256         : 045f8646...
  download size  : 165.0 KiB
  installed size : 442.0 KiB
```

`--install` 之后自动走安装流程。

## 建仓库

```bash
scrab mkrepo ./srv/scrab-repo/official --name official --sign ./keys/scrab.key
```

会扫描目录里所有 `.scb`，读它们的 `scrab.toml`，写 `scrab-index`，签名出 `scrab-index.sig`，并把公钥写成 `scrab.pub`。每次 `generation` 递增（unix 时间戳）。

## 缓存

```bash
scrab clean     # 清空 /var/cache/scrab/{pkgs,build}
```

## 装到别处（`--root`）

```bash
scrab --root /mnt/target install hello
scrab --root /mnt/target upgrade
scrab --root /mnt/target list --installed
```

所有路径（配置、数据库、缓存、载荷）都走 `--root` 前缀。e2e 测试就是这么跑的，不需要 root 权限，也不会碰宿主系统。钩子在这种情况下会在 `<root>` 目录里直接执行，并拿到 `SCRAB_ROOT` 环境变量。

## 退出码

`0` 成功；`1` 失败（参数错误、依赖解不开、校验失败、钩子失败等）。所有失败都会把原因写到 stderr，前缀是 `error: `。

## 用 Debian/Ubuntu 源当仓库

```bash
scrab repo add ubuntu https://mirrors.aliyun.com/ubuntu \
    --type deb --suite jammy --component main \
    --keyring /usr/share/keyrings/ubuntu-archive-keyring.gpg
scrab sync
scrab search hello
scrab info hello
scrab install hello
```

`scrab repo add` 的 deb 专用参数：`--type deb`、`--suite <jammy|bookworm|stable>`、`--component <main|universe>`、`--keyring <file>`。写进配置文件后长这样：

```toml
[[repo]]
name = "ubuntu"
url = "https://mirrors.aliyun.com/ubuntu"
type = "deb"
suite = "jammy"
component = "main"
keyring = "/usr/share/keyrings/ubuntu-archive-keyring.gpg"
```

典型输出：

```
:: syncing ubuntu from https://mirrors.aliyun.com/ubuntu (deb archive)
:: ubuntu: Release signature OK (ubuntu-archive-keyring.gpg)
:: ubuntu: 6090 package(s) from jammy/main/amd64 (verified against Release)
:: ubuntu: 6090 package(s) indexed

:: downloading pool/main/h/hello/hello_2.10-2ubuntu4_amd64.deb from ubuntu
:: installing gcc-12-base 12-20220319-1ubuntu1
:: installing libgcc-s1 12-20220319-1ubuntu1
:: installing libcrypt1 1:4.4.27-1
:: installing libc6 2.35-0ubuntu3
:: installing hello 2.10-2ubuntu4
:: transaction finished: 5 package(s)
```

注意：deb 包的 maintainer 脚本不执行，会以 `debian-postinst.sh` 之类存进 `var/lib/scrab/local/<pkg>/hooks/`；`gpgv` 用于验签，`.zst`/`.xz` 载荷走内置解码器，PATH 里没有 `zstd`/`xz` 也能装。

## 用 Arch 镜像当仓库

```bash
scrab repo add archlinux https://mirrors.ustc.edu.cn/archlinux --type arch
scrab sync
scrab search tree
scrab install tree --from archlinux
```

`--type arch` 的 sync 不给远端写任何东西，只做三件事：

1. 抓 `<mirror>/<repo>/os/<arch>/<repo>.db`，`<repo>` 默认 `core` 与 `extra`（`--component core,extra,multilib` 可以改，某个 404 会被跳过并在末尾提示）。
2. 那个 `.db` 其实是 gzip 过的 tar，每个包一个目录、一个 `desc` 文件，内容按 `%KEY%` 分段（`%FILENAME%`、`%NAME%`、`%VERSION%`、`%DEPENDS%`、`%SHA256SUM%`、`%ISIZE%` …），逐段解析成内部索引格式。`%VERSION%` 里的 `<epoch>:` 与结尾 `<pkgrel>` 会拆出来，跟导入时从 `.PKGINFO` 读到的版本对齐。
3. 写回 `var/lib/scrab/sync/<repo>/scrab-index`，之后 `search` / `info` / `resolve` 与自建索引完全一致。

`.db` 里的 `%FILENAME%` 是相对 `<repo>/os/<arch>/` 的，索引里会补成相对镜像根的完整路径，这样下载和 deb 的 `pool/...` 走同一条代码。

典型输出：

```
:: syncing archlinux from https://mirrors.ustc.edu.cn/archlinux (arch archive)
:: archlinux: 300 package(s) from core/os/x86_64
:: archlinux: 15387 package(s) from extra/os/x86_64
:: archlinux: 15687 package(s) indexed

:: downloading extra/os/x86_64/tree-2.3.2-1-x86_64.pkg.tar.zst from archlinux
:: installing tree 2.3.2-1
:: transaction finished: 1 package(s)
```

Arch 的 `.db` 本身没有签名，能保护你的只有镜像的 TLS；`require_signature = true` 时 `repo add` 会直接提醒这一点。要走签名得用 `.db.sig`（每个包一个 detached PGP 签名），目前没接。

## 装别的发行版的包（.rpm / .apk / .pkg.tar.zst / .txz ...）

scrab 只装 `.scb`，别的格式会先被转换成 `.scb`，然后走完全一样的安装流程。

```bash
scrab formats                       # 支持哪些格式
scrab import ./firefox.rpm          # 只转换，打印元数据，不安装
scrab install ./firefox.rpm         # 转换 + 安装
```

支持的扩展名：`.deb` `.rpm` `.pkg.tar.zst`（含 `.xz/.gz/.bz2` 变体）`.apk` `.xbps` `.xpak` `.tbz2` `.txz` `.tgz` `.tazpkg` `.kpkg` `.drv` `.scm` `.eopkg` `.pisi`。`.ebuild` 只能读元数据（它是源码配方，不是二进制包）。

典型输出：

```
$ scrab import ./which-2.25_1.x86_64.xbps
imported        which-2.25-1  (xbps)
  arch        x86_64
  summary     Displays where a particular program in your path is located
  homepage    http://savannah.gnu.org/projects/which
  depends     glibc>=2.41-1
:: wrote /var/cache/scrab/pkgs/which-2.25.scb
```

注意：外来包的 maintainer 脚本（`postinst`、`doinst.sh`）**不会被运行**，只保留在包里并给出告警；soname 依赖（`libc.so.6(GLIBC_2.34)`）会被丢弃并计数告警。

## C 库是哪来的

rootfs 里的 C 库不是从别的发行版借的：`image/build-libc.sh` 用上游源码编 glibc 与 OpenSSL（内核 UAPI 头来自我们自己的 6.6 内核），产物打成 `silicrab-libc-0.1-<arch>.tar.xz`；`image/libc-package.sh` 再把它包装成真正的包 `silicrab-libc` 装进镜像/rootfs，所以它是被包管理器管着的，不是一堆散落文件。

```bash
scrab info silicrab-libc      # Name / Version 2.39-1 / Provides ...
scrab info glibc              # 同一条记录，Provided as: glibc=2.39
scrab info libc6              # Provided as: libc6=2.39
scrab list | grep silicrab-libc
```

`Provides` 是这里的关键：外来包的 `Depends: glibc`、`libc6`、`libcrypto3` 由它满足，所以 Arch 的 `tree` 装完能直接跑：

```
# scrab install -y tree --from archlinux
:: installing tree 2.3.2-1
:: transaction finished: 1 package(s)
# tree --version
tree v2.3.2 (c) 1996 - 2026 by Steve Baker, Thomas Moore, ...
```

在这之前（0.1 早期镜像）装同样的包会得到 `sh: fork/exec /usr/bin/tree: no such file or directory`——那是内核在说找不到 `/lib64/ld-linux-x86-64.so.2`，不是 scrab 的问题。现在 `/lib64/ld-linux-x86-64.so.2`、`libc.so.6`、`libssl.so.3`、`libcrypto.so.3` 都在镜像里，且由 `silicrab-libc` 提供。

库文件本身还是受保护的：从外部仓库装 `libc6` 会被拦（除非 `--allow-protected`），因为我们只要自己编的这份。

## 不让 scrab 装系统组件

默认就有：C 库、bash、coreutils、工具链、内核、init 这些名字，凡是**外来格式**的包，依赖求解时视为「本体自备」，既不下载也不安装。

```bash
$ scrab install hello            # 来自 ubuntu 源
:: provided by Silicrab itself, not imported: libc6
:: downloading pool/main/h/hello/hello_2.10-2ubuntu4_amd64.deb from ubuntu
...
:: transaction finished: 1 package(s)
```

显式要装核心组件会被拒绝：

```bash
$ scrab install libc6
error: libc6 is a core Silicrab component (the C library is built by Silicrab) -- refusing to take it from "ubuntu". Override with --allow-protected if you really mean it
```

开关：

```bash
scrab install libc6 --allow-protected     # 我就要外来源的 libc6
```

```toml
# /etc/scrab/scrab.toml
[options]
protect_core = false                       # 整个机制关掉
protected = ["libc6", "bash", "kernel*"]   # 替换内置名单
```

自有的 `.scb` 不受影响：`scrab install scrab` 照样能把 scrab 自己装上。

## 多个源，各叫各的名字

```bash
scrab repo add official https://repo.silicrab.org/official
scrab repo add debian   https://mirrors.aliyun.com/debian --type deb --suite bookworm --component main --keyring /usr/share/keyrings/debian-archive-keyring.gpg
scrab repo add alpine   https://dl-cdn.alpinelinux.org/alpine/latest-stable/main/x86_64 --type deb
scrab repo list
```

```
NAME             TYPE   SUITE                  STATE      URL
official         scrab  -                      synced     https://repo.silicrab.org/official
debian           deb    bookworm/main          synced     https://mirrors.aliyun.com/debian
```

名字必须唯一，重名会被拒绝（`scrab repo remove <name>` 再换名加）。`local` 永远是隐式的本地源。

## 只从某个源安装：`--from`

```bash
scrab install python3 --from debian
```

```
:: source pinned to "debian"
...
:: transaction finished: 33 package(s)
```

规则：

- 目标包和它的依赖优先在这个源里找；该源没有匹配构建时才回落到别的源，并打印 `note: ...` 说明回落到哪里。
- 源名写错会直接报错并列出已知源：`error: --from "debian": no such source (known: local, official, ubuntu)`。
- 核心组件保护照旧生效：`--from ubuntu` 也不会把 `libc6` 装进来。

## 别家的安装脚本是真跑的

装 `.deb`/`.rpm` 时，包里的 `postinst` / `%post` 会被执行，环境是 `chroot` 进目标 root，`dpkg`、`dpkg-query`、`update-alternatives`、`dpkg-divert`、`ucf`、`deb-systemd-helper`、`service` 这些命令换成 scrab 自己的实现：

- `dpkg-query -W -f '${Status}' x` → 查 scrab 数据库，真的回 `install ok installed`；包不在就返回 1
- `dpkg --compare-versions 1.2 lt 1.10` → 用 Deb 排序比较
- `update-alternatives --install ...` → 真的建 `/usr/bin/editor` 这类 symlink
- `dpkg-divert --add --rename /usr/bin/x` → 真的把文件改成 `x.distrib` 并记账
- `ucf` → 不覆盖用户改过的配置，冲突时写 `xxx.scbnew`
- `policy-rc.d` 装成 `exit 101`，所以服务不会被尝试启动（Debian 自己的规矩）

执行条件（三条，缺一条就不跑，并且明确告诉你）：

```bash
# 真机安装（root 就是 /）             -> 直接跑
sudo scrab install ./firefox.rpm
# 装进一个目录：需要 root 且目录里有 /bin/sh
sudo scrab --root /mnt/target install ./firefox.rpm
# 非 root（无论 --root 指向哪）         -> 不跑外来脚本；SCRAB_ROOT 不是牢，脚本里写死的绝对路径会落到宿主机
#                                        原生 hook（自己 recipe 的 pre_install.sh 等）照常跑，SCRAB_ROOT 指向 --root
# 目录里没有 shell                      -> 不跑脚本，改用翻译后的 hook，并打警告

# 非 root 但就是要跑（= 在宿主机上执行），显式答应：
scrab --root /mnt/target --allow-foreign-scripts-in-root install ./firefox.rpm
```

空 root 里没有 `/bin/sh` 是正常的：它还没被引导。先有条 shell（自己的交叉工具链，或者装 `dash`/`bash`）脚本才能真正跑。

不想跑脚本：

```bash
scrab install ./firefox.rpm --no-foreign-scripts   # 只跑翻译后的 hook
scrab install ./firefox.rpm --no-scripts           # 什么都不跑，只落文件
```

## alternatives

```bash
$ scrab alternatives
GROUP            LINK                         PRIO   CANDIDATE
editor           /usr/bin/editor              60     /usr/bin/fakenews (fakenews)
```

同一组挑目标存在且优先级最高的，卸载删记录重挑，组空了移除链接；链接位置是普通文件就不动只警告。脚本里调 `update-alternatives` 也会落到这张表里（归属记成 `foreign-script`）。

## 看每个 adapter 能干什么

```bash
$ scrab formats
ADAPTER  KIND    SCRIPTLETS         ALTERNATIVES EXTENSIONS
scb      binary  none               -            .scb
deb      binary  translate+preserve native       .deb .udeb
rpm      binary  translate+preserve native       .rpm
arch     binary  preserve           -            .pkg.tar.zst ...
```

`scrab import ./x.xbps` 把转换结果留在本地缓存；`scrab install ./x.rpm` 是一次内联 preflight，装完删临时 `.scb`，不入库。

## 升级、索引与状态

```bash
scrab upgrade                     # 跟着每个已装包的 origin 源升；源没了才回落全局并打 note
scrab upgrade --from ubuntu       # 强制换源
scrab sync                        # 索引 generation 变小会被拒绝（防重放旧签名索引）
scrab sync --allow-downgrade-index # 仓库真的重建过才用这个
scrab check                       # degraded 的包会单独列出来：post_install 失败过，文件在、状态没配完
scrab reinstall <pkg>             # 重跑脚本，把 degraded 修回来
```

post_install 失败**不回滚文件**（和 dpkg 的 half-configured 一样），包被标成 degraded；pre_install 失败则事务不开始。
