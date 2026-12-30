# Scrab 设计与格式规范

这份文档描述 Scrab Package Manager 的**实际实现**（不是设想），所有格式都能在 `scrab/` 源码里对上号。

## 1. 总体结构

```
silicrab/
├── scrab/        # 包管理器本体（Go，纯标准库，无第三方依赖，约 3800 行）
├── bin/scrab     # 编好的静态二进制
├── recipes/      # 示例 recipe：hello（真实源码构建）、scrab-bin（自举）
├── lfs/          # 从零构建发行版的 12 个阶段脚本 + 源码清单 + 校验和
├── tests/        # e2e.sh 端到端测试 + 测试用 recipe 夹具
└── docs/         # 本文档、命令手册
```

数据流：

```
recipe (Scrabuild + scrab.toml)
   └─ scrab build ──> .scb ──> scrab-repo 目录 ──> mkrepo ──> scrab-index(+.sig)
                                                                   │
                                    scrab repo add + key trust     │
                                                                   ▼
   scrab sync ──> /var/lib/scrab/sync/<repo>/scrab-index ──> 溶剂求解 ──> scrab install
                                                                          │
                                                        /var/lib/scrab/local/<pkg>/
```

## 2. 包名与版本

- 文件名固定为 `<name>-<pkgver>-<pkgrel>.scb`，例如 `firefox-128.0-1.scb`。
- 完整版本是 `[epoch:]pkgver-pkgrel`，epoch 存在 `scrab.toml` 的 `epoch` 字段里（不进文件名）。
- 版本比较只有**一个入口** `Version.Compare`，按来源格式分派：**同格式用各自规则**（`.scb` 与 `.rpm` 用 rpmvercmp，`.deb` 用 dpkg 排序），**跨格式一律 Deb 排序**。跨格式没有可信的共同语义，Deb 排序是三者里最保守的一种；`Version.Format` 记录来源格式，调用方不需要自己判断。
- `byName` 里跨源同名包的胜者：先比版本（跨格式按上一条），版本相同则取 `[[repo]]` 顺序里靠前的那个源。
- 外来包的缓存文件名把版本里的 `-`、`:` 写成 `_`，**epoch 非 0 时也写进文件名**（`epoch=1` 的 `2.35-0ubuntu3` → `libc6-1_2.35_0ubuntu3.scb`），所以 `epoch=1` 与 `epoch=2` 的同名同版本包不会撞键、不会互相覆盖。`<name>-<version>` 从右往左切永远无歧义；包内 `scrab.toml` 才是权威，文件名只是缓存键。
- 依赖表达式支持 `name`、`name=ver`、`name>=ver`、`name<=ver`、`name>ver`、`name<ver`。
- `provides` 用**同一个表达式解析器**（`name` 或 `name=ver`）：`provides = ["www-browser", "libfoo=1.2"]`。虚包带版本时，`depends = ["libfoo>=1.0"]` 由 `Satisfies` 判定，不是按名字糊过去。

## 3. `scrab.toml` —— 元数据

一个包的全部元数据都在这个文件里，二进制包、源码包、仓库索引、本地数据库都用同一套 schema。

```toml
[package]
name        = "hello"
version     = "2.12.2"        # pkgver
release     = 1               # pkgrel
epoch       = 0
arch        = "x86_64"        # 或 "any"
description = "GNU Hello ..."
url         = "https://www.gnu.org/software/hello/"
license     = ["GPL-3.0-or-later"]
groups      = ["base"]
depends     = []              # 运行时依赖
optdepends  = []
makedepends = ["gcc", "make"] # 只用于 build
provides    = ["www-browser", "libfoo=1.2"] # 可被别包当依赖满足；与 depends 同一套表达式
conflicts   = ["firefox-esr"]
replaces    = []
backup      = ["/etc/scrab/scrab.toml"]  # 用户可改的配置，check 时豁免

# 构建期源码（仅 recipe 需要）
[[source]]
url      = "https://ftp.gnu.org/gnu/hello/hello-2.12.2.tar.gz"
fallback = ["https://mirrors.aliyun.com/gnu/hello/hello-2.12.2.tar.gz"]
sha256   = "5a9a996d..."
extract  = true

# 仅本地数据库会写这一段
[install]
reason   = "explicit"          # explicit | dependency
date     = "2026-12-30T03:12:34Z"
scripts  = ["post_install.sh"]
degraded = false               # true: post_install 失败过，文件在、状态没配完（scrab check 报出）
```

`fallback` 是同一份文件的镜像列表：`scrab build` 按 `url` → `fallback` 顺序试，谁先答应就用谁，下载完仍按同一个 `sha256` 校验，所以镜像站被投毒也过不去。`ftp.gnu.org` 这类会限流的源必须配它。

打包时 `scrab build` 会自动补 `size`（安装后占用）、`builddate`、`packed_size`、`sha256`、`filename`。

## 4. `.scb` —— 二进制包

gzip 压缩的 tar 流，成员顺序固定：

| 成员 | 说明 |
|---|---|
| `scrab.toml` | 元数据 |
| `manifest.tsv` | 文件清单，见下 |
| `.scrab/post_install.sh` 等 | 可选钩子，最多 6 个：`pre_install` `post_install` `pre_upgrade` `post_upgrade` `pre_remove` `post_remove` |
| `data/usr/bin/hello` | 载荷，剥掉 `data/` 前缀后就是绝对路径 |

`manifest.tsv` 每行 6 列，`\t` 分隔：

```
/usr/bin/hello	<sha256>	755	24576	f	-
/usr/lib/libfoo.so.1	-	777	0	l	libfoo.so.1.0
/usr/share/doc/hello	-	755	0	d	-
```

列依次是：绝对路径、sha256（目录/链接写 `-`）、八进制权限、字节数、类型（`f` 文件 / `d` 目录 / `l` 符号链接）、链接目标。

**校验是两层**：仓库索引给整个 `.scb` 文件的 sha256，`manifest.tsv` 给每个文件的 sha256。安装时两边都比对，任何一个不符就报错回滚。

## 5. `.scbsrc` —— 源码包

同样是 gzip tar，内容是 recipe 目录：`scrab.toml` + `Scrabuild` + 补丁/本地源文件。

```
hello-2.12.2-1.scbsrc
├── scrab.toml
├── Scrabuild
└── fix-build.patch
```

## 6. `Scrabuild` —— 构建脚本契约

普通 bash 脚本，由 `scrab build` 用 `bash` **source** 执行。注入的环境变量：

| 变量 | 含义 |
|---|---|
| `startdir` | recipe 目录（已复制进构建工作区） |
| `srcdir` | 所有 `[[source]]` 解包的位置 |
| `pkgdir` | 暂存根；往里写的每个文件就是包载荷 |
| `scrab_name` `scrab_version` `scrab_release` `scrab_arch` `scrab_jobs` | 元数据与并行度 |
| `meta` | `[package] meta = true` 时为 `true`，见下 |

两种写法都支持，可混用：

`package()` 结束时 `$pkgdir` 不能为空——空载荷通常是 recipe 写错了。唯一例外是**元包**（只有依赖、没有文件）：在 `scrab.toml` 的 `[package]` 写 `meta = true`，构建时会放过空 `$pkgdir` 并打一行 note。

```bash
# A. 阶段函数（类 PKGBUILD），按 prepare -> build -> package 调用
prepare() { cd "$srcdir/hello-2.12.2"; ./configure --prefix=/usr; }
build()   { cd "$srcdir/hello-2.12.2"; make -j"$scrab_jobs"; }
package() { cd "$srcdir/hello-2.12.2"; make DESTDIR="$pkgdir" install; }

# B. 直接从上往下执行（见 tests/fixtures/libfoo-1.0/Scrabuild）
gcc -O2 -shared -o "$startdir/libfoo.so.1.0" "$startdir/libfoo.c"
install -Dm755 "$startdir/libfoo.so.1.0" "$pkgdir/usr/lib/libfoo.so.1.0"
```

规则：`package()` 结束时 `$pkgdir` 不能为空，否则构建失败。`[package]` 的 `size` 等字段由打包阶段回填，recipe 不用写。

## 7. `scrab-index` —— 仓库索引与签名

仓库目录就是「一堆 .scb + 一个索引 + 一个签名」：

```
official/
├── hello-2.12.2-1.scb
├── libfoo-1.0-1.scb
├── scrab-index          # TOML
├── scrab-index.sig      # ed25519 签名
└── scrab.pub            # 公钥，方便分发
```

```toml
[repo]
name       = "official"
generation = 1798571553   # 严格递增：mkrepo 取 max(now, 上次+1)
created    = "2026-12-29T19:12:33Z"
arch       = "x86_64"

[[package]]
name = "hello"
version = "2.12.2"
release = 1
epoch = 0
arch = "x86_64"
description = "..."
depends = []
provides = []
conflicts = []
size = 452608            # 安装后占用
packed_size = 168961     # .scb 大小
sha256 = "b281b202..."
filename = "hello-2.12.2-1.scb"
builddate = "2026-12-29T19:11:26Z"
```

`scrab-index.sig`：

```toml
algorithm = "ed25519"
key_id    = "4a390075dfb4cb22"   # sha256(公钥) 前 8 字节的 hex
signature = "base64(...)"
```

签名对象是 `scrab-index` 的**原始字节**，所以任何空白改动都会验签失败（e2e 里专门测了「往索引末尾加一行注释 → sync 拒绝」）。

索引序列化是**确定性**的：包按 `name → version → arch` 排序，字段顺序固定，同一包集两次 `mkrepo` 产出字节完全相同，签名因此可复现。

索引条目里带 `format`（deb 源同步时写 `deb`，原生源写 `scb`），solver 直接用这个字段，不需要反查所属 repo 的 type；repo 的 `type` 只在同步阶段决定怎么抓索引。

`generation` 客户端也要用起来：`sync` 时把新索引的 `generation` 和本地缓存比，**变小就拒绝**（`--allow-downgrade-index` 才放行）。攻击者可以重放一份旧的、签名完全合法的索引，不比较 generation 就会静默降级到有漏洞的包；`mkrepo` 保证严格递增，所以正常情况下这个比较不会误伤。

信任锚在 `/etc/scrab/trusted.d/<repo名>.key`，格式：

```toml
algorithm  = "ed25519"
key_id     = "4a390075dfb4cb22"
public_key = "base64(...)"
```

`scrab key trust official scrab.pub` 就是把这个文件装进去。没装信任锚而 `require_signature = true` 时，`sync` 会直接报错并给出该跑的命令。

## 8. 磁盘布局（`--root` 下同理）

| 路径 | 内容 |
|---|---|
| `/etc/scrab/scrab.toml` | 配置：arch、require_signature、jobs、dbpath、cachedir、`[[repo]]` 列表 |
| `/etc/scrab/trusted.d/<repo>.key` | 仓库信任锚 |
| `/var/lib/scrab/local/<name>/scrab.toml` | 已装元数据（`[install]` 含 reason/date/scripts/degraded） |
| `/var/lib/scrab/local/<name>/manifest.tsv` | 已装文件清单 |
| `/var/lib/scrab/local/<name>/hooks/*.sh` | 安装时存下的钩子，卸载时重放 |
| `/var/lib/scrab/sync/<repo>/scrab-index` | 已验签的索引缓存 |
| `/var/lib/scrab/bin/scrab` | 静态二进制副本；chroot 里跑 maintainer 脚本时该目录**前置进 PATH**，脚本里的 `dpkg-query` 才是我们的 shim |
| `/var/lib/scrab/alternatives/<group>` | alternatives 组状态（prio / link / candidate） |
| `/var/lib/scrab/diversions` | `dpkg-divert` 记录（from / to / owner） |
| `/var/cache/scrab/pkgs/` | 下载的 .scb |
| `/var/cache/scrab/src/` | 构建源码缓存 |
| `/var/cache/scrab/build/` | 构建工作区与产物 |

## 9. 事务模型

安装/升级是**逐包事务**，不是全局事务：

1. 解包前把将被覆盖的每个已存在**普通文件/符号链接**（manifest 里 `f`/`l`）`rename` 成 `<path>.scrabtxNN`（`Tx.prepare`）。**目录不进备份表**：目录只合并，同名目录里各包的文件互不覆盖；目录本身被当成“文件”来占位的冲突单独在 Preflight 检测（包 A 要 `/usr/lib/foo` 是文件、包 B 要它是目录 → 直接报错）。`NN` 是**本次安装事务内的备份序号**（00、01…按备份顺序递增），只用于同一事务内区分备份，不是全局事务日志。
2. 写入新文件，同时记录写过的路径（`Tx.addWritten`）。
3. 成功 → 删除备份（`Commit`）；失败 → 删新文件、把备份改回原名（`Rollback`）。
4. 只在 `db.Put` 成功后才 `Commit`，所以数据库里不会出现半个包。回滚时先删本次写入的文件，再从最深的目录往上删空目录，最后删自己，不会留空壳目录树。

升级还会做**陈旧文件清理**：旧 manifest 里有、新 manifest 里没有的路径会被删掉（`removeStale`），并向上剪掉空目录（不会删到根）。

一个事务里装多个包时，如果第 2 个包失败，第 1 个包已经提交 —— 这一点和 pacman 一致（它也是逐包提交）。要更强的一致性需要写全局日志，目前没做，见 §12。

## 10. 钩子执行

**下面的条件表只适用于外来的 maintainer 脚本 / scriptlet**。原生 hook（`pre_install.sh`、`post_install.sh` 等）是发行版或用户自己的 recipe 产的，信任级不同，**始终执行**（非 root 时就在宿主机 shell 里跑，`SCRAB_ROOT` 指向 `--root`，见 §12 第 8 条）。

外来脚本的条件：

- **真机 root = `/` + uid 0** → 直接在宿主上跑；`PATH` 前置 `/var/lib/scrab/bin`，脚本里的 `dpkg-query` 命中 shim。
- **root 是目录 + uid 0 + `<root>/bin/sh` 存在** → `chroot <root> /bin/sh -c 'cd / && .../hooks/x.sh'`，`PATH` 前置 `/var/lib/scrab/bin`（chroot 后即 root 内那份静态二进制）。
- **root 是目录 + 非 root** → 默认**不执行**外来脚本，只跑翻译 hook。原因写死：`SCRAB_ROOT` 只是约定，脚本里写死的 `/usr/bin/foo` 会落到**宿主机**。真要跑必须显式 `--allow-foreign-scripts-in-root`，日志会打出警告。**非 root 执行脚本 = 在宿主机上执行**，没有例外。
- **root 是目录 + 没有 `/bin/sh`** → 不执行，只跑翻译 hook（空 root，还没引导）。

钩子失败语义照 dpkg：

时序（一条包内固定顺序，没有第二种可能）：**解包写文件 → `db.Put(degraded=false)` + `Commit` → 跑 `post_*` → 失败再 `db.Put(degraded=true)`**。所以任何时刻都不会出现“文件在、db 里没有这个包”；degraded 是同一个包的第二次写，不是另开事务。

- `pre_*` 失败 → 事务不开始，文件不动，退出非 0。
- `post_*` 失败 → **不回滚**：文件留在盘上（脚本可能已经把服务、alternatives、别的包都改了，回滚只会更糟），数据库标记 `degraded = true`，退出非 0，`scrab check` 单独列出并提示 `scrab reinstall <pkg>`。这就是 dpkg 的 half-configured。
- **翻译 hook**（17.3 那套，只在真脚本跑不了时用）失败只警告，不改变事务结果：它不是脚本本身，不该因为 `ldconfig` 缓存刷新失败就把包判成 degraded。

非 root 跑翻译 hook 时同样注入 `SCRAB_ROOT=<root>`（`runHook` 对所有非 chroot 执行都设这个变量），所以 `${SCRAB_ROOT:-/}/sbin/ldconfig` 不会打到宿主机。
- 钩子在安装前就被复制进 `local/<pkg>/hooks/`，所以 `.scb` 从缓存里被清掉后，`scrab remove` 仍然能重放 `pre_remove`。

## 11. 依赖求解

`Solver` 同时看「已装数据库」和「所有已同步索引」：

- `byName`：每个包名取胜者——版本高者优先，版本相同则**配置里排在前面的仓库**优先。
- `providers`：`provides` 里的名字也进候选池，`libfoo.so.1` 这种虚包能被依赖命中。**带版本的 provides 走同一个 `Satisfies`**：`provides = ["libfoo=1.2"]` 能满足 `libfoo>=1.0`，不会按名字硬匹配。
- 架构过滤：`arch` 等于本机 `arch` 或 `any` 才进候选。
- 解析：目标 → 后序 DFS 收集依赖 → 得到拓扑序（依赖总在被依赖之前）；遇到循环依赖时断开环并继续（运行时兜底，构建期应当避免）。
- 求解完成后做**闭合校验**：每个待装包的每条依赖，必须被「本次计划 ∪ 已装集合」满足，否则报错退出，不会装到一半才发现缺依赖。
- 冲突检查分两级：包级（`conflicts` × 已装/同事务）和文件级（两个包是否声明同一路径、路径是否已被别的已装包占用）。**文件级只对 manifest 里 `f` 类型生效**，并豁免 `update-alternatives` 的 link/candidate 与 `dpkg-divert` 记录里的路径——否则 `/usr/bin/editor` 这种合法共享会被误判成冲突。
- 循环依赖断环后仍能装，但**环内钩子顺序不保证**（环上的拓扑序本来就是任意的），文档不假装它有序。

## 12. 已知取舍与待办

诚实清单，按重要性排序：

1. **索引是单文件全量**，没有增量/压缩 db。仓库到几万个包时需要改成 `scrab-index.tar.gz` 分片。
2. **没有全局事务日志**。多包事务中途失败会留下前面已提交的包，需要 `scrab check` + 重试。
3. **构建无沙箱**：`scrab build` 直接在宿主上跑 recipe，不做 chroot/fakeroot。要做的话建议 `systemd-nspawn` 或 `unshare -r` 包一层。
4. **备份配置只做了半套**：`backup` 文件在 `check` 里豁免、被改动后卸载保留成 `.scbsave`；**原生 `.scb` 升级不生成 `.scbnew`**，只有走 `ucf` shim 的 deb 包会（§17.2）。三路冲突（用户改了且包也改了）当前策略就是「保留用户版 + 写 `.scbnew`」。
5. **下载串行**，没做断点续传与镜像回退。
6. **TOML 是子集实现**：支持表、表数组、点号键、多行字符串、数组、内联表；不支持日期类型的原生表示（按字符串存）。
7. **`.scb` 本身不签名**，只签索引（sha256 锚在索引里），这是 pacman 的做法，够用但要保证索引签名可靠。
8. **非 root 场景不隔离**：外来脚本会被拒绝执行（§10），但原生 hook 仍在宿主 shell 里跑 recipe 提供的脚本 —— 只该信任自己构建的包。

## 13. Debian/Ubuntu 仓库（type = "deb"）

`[[repo]]` 多三个键：

```toml
[[repo]]
name      = "ubuntu"
url       = "https://mirrors.aliyun.com/ubuntu"
type      = "deb"
suite     = "jammy"        # dists/<suite>/
component = "main"         # <component>/binary-<arch>/Packages.*
keyring   = "/usr/share/keyrings/ubuntu-archive-keyring.gpg"
```

同步链路（`scrab sync`）：

1. `dists/<suite>/InRelease`（拿不到则退 `Release` + `Release.gpg`），用 `gpgv --keyring <keyring>` 验 OpenPGP 签名。`require_signature = true` 且没配 keyring 时直接拒绝同步——不验签就信 Debian 的元数据等于把 root 送人。
2. 在 Release 的 `SHA256:` 段里找 `<component>/binary-<arch>/Packages.{xz,gz,}`，下载后比对 sha256，不符即删并报错。
3. 解析 stanza 成内部索引：`Package→name`、`Version→epoch+version`（debian revision 留在 version 里，`release=0`）、`Installed-Size→size`、`Size→packed_size`、`Depends+Pre-Depends→depends`、`Breaks+Conflicts→conflicts`、`Section→groups`、`Filename` 保留 `pool/...` 相对路径。
4. 索引写回 `var/lib/scrab/sync/<repo>/scrab-index`，格式与自研索引完全一致，每个 package 条目带 `format = "deb"`——格式跟着包走，不靠 solver 反查 repo。

版本比较：deb 与 deb 走 `debVercmp`（dpkg 算法：`~` 小于空、字母小于非字母、数值段按数值比）；deb 与别的格式比较时同样走 dpkg 规则。统一口径见 §2。

安装链路：`Preflight` 里把 `.deb` 转成 `.scb`——`ar` 里取 `control.tar.*` 与 `data.tar.*`，control 的 `Description/Homepage/Depends/Conflicts/conffiles` 用来补全元数据（`conffiles` 进 `backup`，改过就不算 modified），`data.tar.*` 解到暂存根，然后 `PackSCB` 打出标准 `.scb`。之后的事务、manifest、钩子、卸载保留 `.scbsave` 全部复用，没有第二套安装器。

架构映射：`x86_64↔amd64`、`aarch64↔arm64`、`i686↔i386`、`armv7h↔armhf`；`all`/`any` 视为通配。

未做：`A | B` 备选依赖、`Multi-Arch`（不同时跑两个架构）、`so:` 形式的 soname 依赖。maintainer 脚本**是真跑的**（§17），`Pre-Depends` 已前置进 `depends` 并按该顺序排序。

版本比较不在本节另立规则：**同格式各自比较器、跨格式一律 Deb 排序**，见 §2。

## 14. 外来包格式（import 层）

scrab 只安装 `.scb`。别的格式一律先 **import** 成 `.scb`，再走同一套 Preflight / Execute / manifest / 钩子管线，不存在第二套安装器。

```
.deb/.rpm/.apk/... ──解析元数据──┐
        │                        ├─→ 暂存根 + scrab.toml + manifest ─→ .scb ─→ 事务安装
        └──解出 payload──→ pkgdir ┘
```

共享零件：`packStage()`（暂存根 → `.scb`）、`writeTarEntry()`（tar 成员落盘，含符号链接/硬链接/权限）、`openCompressed()`（按**魔数**选 gzip/xz/zstd/bzip2，不看扩展名）、`deriveFromFilename()`（文件名兜底解析 name-version-arch）、`normalizeVersion()`（`1.0-r3`、`2.25_1` → `1.0-3`、`2.25-1`）。

| 格式 | 容器/结构 | 元数据来源 | 实现要点 |
|---|---|---|---|
| `.deb` | ar + control.tar.* + data.tar.* | `control`、`Packages` 索引 | 见 §13 |
| `.rpm` | lead(96) + signature header + main header + cpio 载荷 | 二进制头 tag（NAME/VERSION/RELEASE/SUMMARY/REQUIRE*） | 自写 header 解析 + `newc` cpio 解包；载荷压缩由 tag `PAYLOADCOMPRESSOR` 决定；`Requires(pre)` 进 `predepends` |
| `.pkg.tar.*` | tar(.zst/.xz/.gz/.bz2) | `.PKGINFO` 的 `key = value` | Arch/Artix/Manjaro；`libfoo.so=1-64` 这类 soname 依赖同样丢弃并计数告警 |
| `.apk` | tar.gz | `.PKGINFO`（同形态，含续行） | 依赖 `so:libc...` 里的 soname 会被丢弃并告警 |
| `.xbps` | zstd tar | `props.plist`（XML plist） | Void 的 `pkgver` 带包名前缀，改用 `version` 字段 |
| `.xpak` / `.tbz2` | tar + 尾部 xpak 段 | 尾部段（NUL 分隔 key/value） | 尾部布局历史上写法不一，**扫 magic + 试两种字段序 + 校验 key 名**，不押一种排版 |
| `.txz` / `.tgz` | tar | `install/slack-desc` | Slackware 没有版本字段，版本只能来自文件名 |
| `.tazpkg` | tar.gz | `receipt`（shell 变量） | payload 在 `fs/` 前缀下，落盘时剥掉 |
| `.kpkg` | tar.gz | 无 | payload + `install/` 脚本（脚本保留不执行） |
| `.drv` / `.sb` / `.lzm` | tar | 无 | Slax 模块，纯 payload |
| `.scm` | tar | 无 | 通用模块，尽力而为 |
| `.eopkg` / `.pisi` | zip（metadata.xml + files.xml + install.tar.xz） | `metadata.xml` | `archive/zip` 读容器，载荷仍走 tar 通道 |
| `.ebuild` | 纯文本脚本 | `DESCRIPTION/DEPEND/RDEPEND/SLOT/KEYWORDS` | **不是二进制包**：只能读元数据，`import` 明确拒绝安装 |

命令：

```bash
scrab import ./firefox.rpm          # 只转换 + 打印元数据
scrab install ./firefox.rpm         # 先转换再安装
scrab formats                       # 支持的格式表
```

**没做的事**（诚实边界）：
- **shell scriptlet 真执行**（dpkg 四段、rpm 六段、Slackware `doinst.sh`、Alpine `.pre-install/.post-install`），靠 `dpkg` 系 shim 支撑（§17）。**非 shell 的跳过并告警**：rpm 的 `%post -p <lua>` 需要 Lua 解释器（没内嵌），只存进元数据不执行，`notes` 里计数。
- 不做 soname 依赖求解：`libc.so.6(GLIBC_2.34)` 这类需求直接丢弃并计数告警，因为 scrab 的依赖是按包名匹配的。
- `.apk` 的签名（`.SIGN.RSA.*`）不校验、`.rpm` 的 GPG 头不校验；信任模型仍是「仓库签名 + 文件 sha256」，import 走的是本地文件路径。

## 15. 核心组件保护（protect_core）

目的：把 Ubuntu/Debian 源当仓库用，是为了拿叶子包（编辑器、工具、库），不是为了把 libc、bash、内核搬进来——否则这个发行版就只是 Ubuntu 的皮。

规则（`protected.go`）：

1. 依赖求解时，若某个**外来格式**（`Format != "scb"`）的候选包名命中保护名单 → 视为「本体自备」，不下载不安装，计划里记一行 `provided by Silicrab itself, not imported: libc6`。
2. 显式 `scrab install libc6` → 直接报错，提示原因与 `--allow-protected`。
3. 自有 `.scb`（含 scrab 自己）**不受影响**，所以 `scrab install scrab` 自举照常。
4. 名单覆盖：C 库（glibc/libc6/musl）、工具链（gcc/binutils/make）、基础工具（bash/coreutils/util-linux/sed/grep/tar/gzip/xz/zstd）、init（systemd/udev/openrc）、内核与引导（linux-image*/grub*/efibootmgr）、文件系统与账户（e2fsprogs/shadow/pam/openssl）、以及**别家的包管理器**（dpkg/apt/pacman/apk-tools/rpm/xbps/emerge）。
5. 配置可覆盖：

```toml
[options]
protect_core = false                       # 整个机制关掉（在别的发行版上把 scrab 当普通包管理器时）
protected = ["libc6", "bash", "kernel*"]   # 替换内置名单，支持尾部 * 前缀匹配
```

6. 逃生舱：`--allow-protected`（`scrab install libc6 --allow-protected`），用于真的想从外来源拉整条链的场景；deb 端到端测试就是用这个开关验证「放开后 chroot 里能跑 hello」。

## 16. 多源与 `--from`

每个源都必须有名字，而且名字唯一：`[[repo]] name` 就是身份，`var/lib/scrab/sync/<name>/` 是它独占的索引缓存，`--from <name>` 直接引用这个名字。

- `repo add` 遇到重名直接拒绝（不再静默覆盖），提示 `scrab repo remove <name>`。
- `repo list` 打印 `NAME / TYPE / SUITE / STATE / URL`，`TYPE` 区分 `scrab`（原生 `.scb` 源）与 `deb`（Debian 归档），`SUITE` 显示 `jammy/main` 这种组合。
- `Solver` 里除了全局的 `byName`，还有 `byRepo[repo][name]`（每源各自的最优版本）。因为全局表只保留最高版本，一旦 `--from` 指向一个版本较低但确实存在的源，全局表会把它藏起来。
- `--from <repo>` 只影响**候选选择**，不影响事务模型：解析、下载、校验、安装、卸载仍是同一条路径。
- `scrab upgrade` 默认**跟着 origin 源**：`origin`（`ubuntu/jammy/main`）第一段就是源名，升级先看这个源有没有更高版本；源被 `repo remove` 或里面没有新版，才回落到全局 `byName` 并打 note。`--from` 可强制换源。
- `repo remove` 不卸载已装包，但会**警告**有多少已装包的 origin 指向它（origin 从此悬空，下次 upgrade 走回落路径），不静默。
- 依赖解析在 `--from` 下先只在该源里找；找不到才回落到全局，并打一行 `note: <dep> (<source> has no matching build, used <other>)`。回落是显式的，不静默。
- 源不存在 → 直接报错并列出已知源名（`local` 永远在列表里）。
- 核心组件保护与 `--from` 正交：即使 `--from ubuntu`，`libc6` 仍然不会被装（除非 `--allow-protected`）。

```bash
$ scrab repo list
NAME             TYPE   SUITE                  STATE      URL
ubuntu           deb    jammy/main             synced     https://mirrors.aliyun.com/ubuntu
localbuild       scrab  -                      synced     file:///tmp/scrab-e2e/repo/official

$ scrab install python3 --from ubuntu
:: source pinned to "ubuntu"
...
:: transaction finished: 33 package(s)
```

## 17. 别家的 maintainer 脚本 / scriptlet：真的执行

外来包最危险的部分是它附带的那段脚本。`.deb` 的 `preinst/postinst/prerm/postrm` 假设 `dpkg`、`ucf`、`update-alternatives`、`ldconfig`、`deb-systemd-helper` 都在；`.rpm` 的 `%pre/%post/%preun/%postun` 假设 rpm 的 scriptlet 环境在。

跳过脚本 = 装了一半；用返回 0 的空壳假装 = 装了个假的。所以 Silicrab 的路线是 **真执行 + 功能性 shim**：脚本原件放进 root 里真的跑，`dpkg`/`dpkg-query`/`update-alternatives`/`dpkg-divert`/`ucf`/`systemctl` 这些命令换成读写真状态的 shim。

### 17.1 执行条件（不满足就不跑，而不是假装跑了）

| 情况 | 行为 |
|---|---|
| root 是 `/` + uid 0（真机安装） | 直接执行，`PATH` 前置 `/var/lib/scrab/bin` |
| root 是目录 + uid 0 + root 里有 `/bin/sh` | `chroot` 执行 |
| root 是目录 + 非 root | **不执行**，改用翻译 hook；要跑必须 `--allow-foreign-scripts-in-root`（等于在宿主机上执行） |
| root 是目录 + 没有 shell | **不执行**，打一条警告，改用翻译后的 hook |

脚本还会读 dpkg 导出的环境变量，所以执行时一并给出 `DPKG_MAINTSCRIPT_NAME`、`DPKG_MAINTSCRIPT_PACKAGE`、`DPKG_MAINTSCRIPT_ARCH`、`DPKG_ROOT=/`、`DPKG_ADMINDIR`。

还有一条和 dpkg 一样的前提：root 里得有 Debian 的 Essential 工具（`dash`、`sed`、`grep`、`coreutils`…），否则 `postinst` 第一行 `sed` 就 127。把 root 引导到有这些工具，是发行版引导的事，不是包管理器能糊过去的。

第三条不是偷懒：没有 chroot 时脚本里的 `/usr/...` 会写到宿主机；没有 shell 时脚本根本没法解释。空 root 里连 shell 都没有，是因为它还没被引导——真正的发行版引导靠交叉工具链（LFS 那条线），不是靠外来 deb。

### 17.2 shim 是真实现，不是 `exit 0`

| 命令 | 真做了什么 |
|---|---|
| `dpkg-query -W/-s/-L/-S`、`-f '${Status}'` | 查 `var/lib/scrab/local` 的数据库与 manifest，版本用 Deb 排序；包不存在时按 dpkg 语义返回 1 |
| `dpkg --compare-versions a lt b` | 用同一套 `debVercmp` 比较，`lt/le/eq/ne/ge/gt` 都实现 |
| `dpkg --print-architecture` | 配置里的 arch |
| `update-alternatives --install/--remove/--set/--query/--display/--list` | 读写 `/var/lib/scrab/alternatives`，并真的建/删 symlink |
| `dpkg-divert --add --rename` / `--remove` | 记录 diversion 表，**并且真的把文件改名/改回** |
| `ucf <new> <dest>` | 目标不存在就拷；内容不同就保留用户版并写 `<dest>.scbnew`，绝不静默覆盖 |
| `deb-systemd-helper` / `systemctl enable/disable/mask/unmask` | 按 unit 的 `WantedBy=` 在 `/etc/systemd/system/*.wants/` 下建/删 symlink |
| `policy-rc.d` | 只在 `root ≠ /`（chroot / 测试根）时装成 `exit 101`，`invoke-rc.d`/`service` 因此跳过服务启动；**真机 root=/ 不装**（否则装个包服务永远起不来），只打一行提示 |
| `dpkg-maintscript-helper`（`symlink_to_dir`/`dir_to_symlink`/`rm_conffile`/`mv_conffile`/`supports`） | 真的改文件：symlink 与目录互换、conffile 移动；拿不准的（非空目录）只警告 |
| `start-stop-daemon`、`systemctl start` | chroot 里没有 init，**报错/跳过并说明**，不谎称服务起来了 |
| `ldconfig` | root 里有真 ldconfig 就不覆盖它，让它自己写 cache；没有就警告 |

shim 只在 root 里**缺这个命令**时才安装，绝不遮蔽 root 自己的工具。shim 是一个指向 `var/lib/scrab/bin/scrab --root / shim <tool>` 的短脚本，用的是静态二进制，所以 chroot 里也能跑。

### 17.3 翻译只作为退路

当脚本不能真跑（17.1 第三条）时，把高频模式翻成原生 hook：`ldconfig`、`systemctl daemon-reload`、`update-alternatives --install`、desktop/icon/mime/font cache、`depmod`。生成的 hook 里所有路径都写成 `${SCRAB_ROOT:-/}/sbin/ldconfig` 这种形式——非 chroot 时不会误跑宿主的 ldconfig；也不带 `set -e`，缓存刷新失败只警告。

**同一阶段不会两边都跑**：脚本执行成功就跳过该阶段的翻译 hook，反之才跑 hook。

### 17.4 卸载同样走脚本

`prerm` 在文件删除前跑，`postrm` 在删除后跑，环境与安装时一致。`--no-foreign-scripts` 可整体关掉（只跑翻译 hook 或什么都不跑，看 `--no-scripts`）。

### 17.5 provenance 写在包里

```toml
adapter = "deb"
origin = "ubuntu/jammy/main"
scripts = "translated+preserved"    # none | translated | preserved | translated+preserved
notes = "ldconfig -> native hook; WARNING dpkg-divert detected: ..."
predepends = ["base-files>=1.0"]
rawdepends = ["depends: libc6 (>= 2.34)"]
alternatives = ["60\t/usr/bin/editor\t/usr/bin/fakenews\teditor"]
```

`scrab info` 原样打印；`scrab formats` 列 adapter 能力（`SCRIPTLETS` / `ALTERNATIVES`）。

### 17.6 依赖语义与版本比较

- **比较器按 §2 分派**：同格式各自比较器，跨格式一律 Debian 排序。`Version.Compare` 是唯一入口。
- **原始字符串不重算**：deb 版本整串保留（`2.10-2ubuntu4` 不拆成 `2.10`+`2`），`ParseVersion` 只在 release 是纯整数时才拆；`rawdepends` 留上游原话。
- **Pre-Depends 不丢**：deb 的 `Pre-Depends`、rpm 的 `Requires(pre)`/`PreReq`（`RPMSENSE_PREREQ`）都写进 `predepends`，并前置进 `depends`（决定解包顺序）。
- **multiarch 限定符**：`foo:amd64` / `foo:any` 解析时剥掉——Silicrab 目前不同时跑两个架构。
