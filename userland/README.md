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

- 词法：单/双引号、反斜杠转义、`$VAR` `${VAR}` `$?`、`$(命令替换)`
- glob：`*` `?` `[a-z]`
- 列表：`;` 换行 `&&` `||` `&`（后台）
- 重定向：`<` `>` `>>` `2>` `2>>`
- 管道：`|`（任意级）
- 变量赋值：`FOO=bar`、`FOO=bar cmd`
- 内建：`cd exit export unset set pwd echo type umask . source`
- 提示符取 `PS1`，登录时读 `/etc/profile`

**还没实现**：`if / for / while / case`、函数、`||` 之外的条件语法、作业控制
（`jobs/fg/bg`）、`~~` 之类的扩展。0.1 的 init 是 Go 而不是脚本，正是为了不依赖
这些；真要写复杂脚本，等 0.2 带 glibc 后把 bash 编出来再替换。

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

## init

`/sbin/init` 就是 `sx init`：

1. 挂 `/proc`、`/sys`、`/dev/pts`、`/run`、`/tmp`；`/dev` 是空的话自己建 tmpfs
   并 mknod 出 null/zero/console 等节点（容器里常见）
2. 从 `/etc/hostname` 设主机名
3. 有 `/opt/silicrab/repo` 就跑一次 `scrab sync`
4. 打印 `/etc/motd`，把控制台交给 `sx sh`
5. shell 退出就重启 shell；一个控制台都没有就一直 sleep——**PID 1 永不退出**，
   否则 Droidspaces 这类运行时会判定 "failed to boot"

## 目录

| 文件 | 内容 |
| --- | --- |
| `main.go` | applet 分发（`argv[0]` 或 `sx <applet>`） |
| `shell.go` | 词法/解析/执行，内建命令，命令替换 |
| `init.go` | PID 1 |
| `applets_core.go` | echo printf pwd true false yes basename dirname seq sleep sync env which id whoami uname hostname date clear tee |
| `applets_fs.go` | ls cat cp mv rm mkdir rmdir ln chmod touch head tail wc |
| `applets_text.go` | grep sort uniq tr cut |
| `applets_sys.go` | mount umount ps kill df du poweroff reboot halt |
| `applets_extra.go` | find stat readlink chown test `[` |
| `util.go` | utsname、uid/gid 名、PATH 查找、执行外部命令 |
