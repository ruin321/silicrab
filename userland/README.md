# sx — the Silicrab userland

`sx` 是 Silicrab Linux 自己的用户空间：**一个静态 Go 二进制**里同时装着 shell、
PID 1 的 init、以及 55 个命令（coreutils 那一层）。0.1 里它把 busybox 彻底换掉了：
`/bin/sh`、`/bin/ls`、`/sbin/init` 全都是指向 `/bin/sx` 的符号链接，没有 busybox 的身影。

```
/bin/sx            # 唯一的可执行文件
/bin/sh   -> sx    # 登录 shell
/sbin/init -> ../bin/sx
/bin/ls   -> sx    # 每个命令都是一个 applet
```

## 构建

```sh
./userland/build.sh          # 出 bin/sx-linux-amd64 与 bin/sx-linux-arm64
```

交叉编译只是 `GOARCH=arm64 CGO_ENABLED=0`，没有任何 libc 依赖，所以 0.1
（无 glibc）里也能直接跑。

## 用法

```sh
sx                    # 进交互 shell
sx sh -c 'ls / | head'
sx ls -l /
sx --applets          # 列出所有命令
```

## shell 支持什么

shell 是真正的 **词法 → 递归下降语法树 → 执行器** 三段式，不是一次性切分字符串：

- 词法：单/双引号、反斜杠转义（引号内的 `\$` 保持字面）、`$VAR` `${VAR}` `$?` `$#` `$$` `$0` `$@` `$*` `$1..$9`
- **变量在运行时展开**，所以 `x=5; echo $x` 看到的是 5，而不是解析时的空值
- 命令替换 `$(...)`、glob：`*` `?` `[a-z]`
- 列表：`;` 换行 `&&` `||` `&`（后台）+ `jobs`/`wait`
- 重定向：`<` `>` `>>` `2>` `2>>` `>&N` `2>&1`，以及 **heredoc** `<<EOF` `<<-EOF` `<<'EOF'`（带/不带变量展开）
- 管道：`|`（任意级；全外部命令走真 pipe 并发，含内建/函数时逐段内存缓冲）
- **控制流**：`if / elif / else / fi`、`while`、`until`、`for name in ...`、`case ... in pat|pat) ... ;; esac`
- **函数**：`f() { ...; }`、`function f { ...; }`，`return` / `$?` / `$#` / 位置参数 / `shift`
- 复合命令：`{ ...; }`、`( ... )`（同进程执行，不是真 fork）
- 变量赋值：`FOO=bar`、`FOO=bar cmd`
- 内建：`cd exit export unset set pwd echo type umask . source break continue return shift jobs wait read : eval exec`
- 提示符取 `PS1`（支持 `\w \u \h \$`），登录时读 `/etc/profile`

还在路上的：`[[ ]]`/算术 `$(( ))`、管道内真 fork 的子 shell、`fg`/`bg` 作业控制、
`trap` 信号。回归用 `tests/e2e-userland.sh`（40 项，包含控制流与 heredoc）。

## applet 清单

```
[  basename cat chmod chown clear cp cut date df dirname du echo env false find
grep halt head hostname id init kill ln ls mkdir mount mv poweroff printf ps pwd
readlink reboot rm rmdir seq sh sleep sort stat sync tail tee test touch tr true
umount uname uniq wc which whoami yes
```

各命令都实现了常用选项：`ls -l -a -h -r -d`、`cp -r`、`rm -rf`、`ln -s`、
`head/tail -n`、`wc -l -w -c`、`grep -i -v -c -n -o`、`sort -n -r -u`、
`cut -d -f`、`find -name -type -maxdepth`、`stat`、`df`、`du -s -h`、`ps`、
`kill -SIG`、`test`/`[` 的 `-e -f -d -r -w -x -z -n -s` 与整数比较。

## 网络：自己的 DHCP 客户端

容器运行时只会给你一个网卡和一个 DHCP 服务器，剩下的要自己配。sx 带一个不依赖外部
工具的 DHCP 客户端（`sx dhcp eth0`，AF_PACKET 手搓 BOOTP + 自己发 REQUEST）：

1. 广播 DISCOVER，收 OFFER，再 REQUEST 收 ACK
2. 用 ioctl 配地址与掩码（`SIOCSIFADDR` / `SIOCSIFNETMASK`），把网卡 up 起来
3. 用 netlink（`RTM_NEWROUTE`）加默认路由
4. 把租约里的 DNS 写进 `/etc/resolv.conf`

`init` 启动时如果发现网卡还没有 IPv4 地址，会自动跑一次；没拿到租约也不会卡住启动。
没有它，容器里就是"有网卡、没地址、没路由"，`scrab sync https://...` 直接报
`network is unreachable`。

## init

`/sbin/init` 就是 `sx init`：

1. 挂 `/proc`、`/sys`、`/dev/pts`、`/run`、`/tmp`；`/dev` 是空的话自己建 tmpfs
   并 mknod 出 null/zero/console 等节点（容器里常见）
2. 从 `/etc/hostname` 设主机名
3. 网卡没地址就跑 DHCP（见上），顺手修好悬空的 `/etc/resolv.conf`
4. 有 `/opt/silicrab/repo` 就跑一次 `scrab sync`
5. 打印 `/etc/motd`，把控制台交给 `sx sh`
6. shell 退出就重启 shell；一个控制台都没有就一直 sleep——**PID 1 永不退出**，
   否则 Droidspaces 这类运行时会判定 "failed to boot"

## 目录

| 文件 | 内容 |
| --- | --- |
| `main.go` | applet 分发（`argv[0]` 或 `sx <applet>`） |
| `shell_lex.go` | 词法：引号、转义、`$` 表达式、heredoc 预处理 |
| `shell_parse.go` | 递归下降语法分析，产出 AST |
| `shell_exec.go` | 执行器：列表/管道/重定向/内建/函数/控制流 |
| `init.go` | PID 1 |
| `net.go` | DHCP 客户端 + 地址/路由/DNS 配置 |
| `applets_core.go` | echo printf pwd true false yes basename dirname seq sleep sync env which id whoami uname hostname date clear tee |
| `applets_fs.go` | ls cat cp mv rm mkdir rmdir ln chmod touch head tail wc |
| `applets_text.go` | grep sort uniq tr cut |
| `applets_sys.go` | mount umount ps kill df du poweroff reboot halt |
| `applets_extra.go` | find stat readlink chown test `[` |
| `util.go` | utsname、uid/gid 名、PATH 查找、执行外部命令 |
