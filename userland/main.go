// Command sx is the Silicrab userland: a shell, a PID-1 init, and a set of
// applets, all in one static binary.  busybox is not involved.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// applets maps an applet name to its entry point.  The binary picks one by
// argv[0] (symlinks in /bin, /sbin and /usr/bin) or by its first argument.
var applets map[string]func(args []string) int

func init() {
	applets = map[string]func(args []string) int{
	"sh":       cmdShell,
	"init":     cmdInit,
	"dhcp":     cmdDhcp,
	"ls":       cmdLs,
	"cat":      cmdCat,
	"cp":       cmdCp,
	"mv":       cmdMv,
	"rm":       cmdRm,
	"mkdir":    cmdMkdir,
	"rmdir":    cmdRmdir,
	"ln":       cmdLn,
	"chmod":    cmdChmod,
	"touch":    cmdTouch,
	"head":     cmdHead,
	"tail":     cmdTail,
	"wc":       cmdWc,
	"echo":     cmdEcho,
	"printf":   cmdPrintf,
	"pwd":      cmdPwd,
	"true":     cmdTrue,
	"false":    cmdFalse,
	"yes":      cmdYes,
	"basename": cmdBasename,
	"dirname":  cmdDirname,
	"seq":      cmdSeq,
	"sleep":    cmdSleep,
	"sync":     cmdSync,
	"env":      cmdEnv,
	"which":    cmdWhich,
	"id":       cmdId,
	"whoami":   cmdWhoami,
	"uname":    cmdUname,
	"hostname": cmdHostname,
	"date":     cmdDate,
	"clear":    cmdClear,
	"tee":      cmdTee,
	"grep":     cmdGrep,
	"sort":     cmdSort,
	"uniq":     cmdUniq,
	"tr":       cmdTr,
	"cut":      cmdCut,
	"mount":    cmdMount,
	"umount":   cmdUmount,
	"ps":       cmdPs,
	"kill":     cmdKill,
	"df":       cmdDf,
	"du":       cmdDu,
	"find":     cmdFind,
	"stat":     cmdStat,
	"readlink": cmdReadlink,
	"realpath": cmdRealpath,
	"chown":    cmdChown,
	"test":     cmdTest,
	"[":        cmdTest,
	"poweroff": cmdPoweroff,
	"console":  cmdConsole,
	"reboot":   cmdReboot,
	"halt":     cmdHalt,
	"mkfs.ext2": cmdMkfsExt2,
	"mke2fs":    cmdMkfsExt2,
	}
}

func appletNames() []string {
	names := make([]string, 0, len(applets))
	for n := range applets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func main() {
	name := filepath.Base(os.Args[0])
	args := os.Args[1:]

	// `sx ls -l` / `sx --list`
	if name == "sx" || name == "silicrab" || strings.HasPrefix(name, "sx-") {
		if len(args) == 0 {
			os.Exit(cmdShell(nil))
		}
		switch args[0] {
		case "--help", "-h", "help":
			usage()
			return
		case "--applets":
			fmt.Println(strings.Join(appletNames(), " "))
			return
		}
		if fn, ok := applets[args[0]]; ok {
			os.Exit(fn(args[1:]))
		}
		fmt.Fprintf(os.Stderr, "sx: unknown applet %q\n", args[0])
		os.Exit(127)
	}

	if fn, ok := applets[name]; ok {
		os.Exit(fn(args))
	}
	fmt.Fprintf(os.Stderr, "sx: unknown applet %q (argv[0])\n", name)
	os.Exit(127)
}

func usage() {
	fmt.Printf("sx - Silicrab userland (shell + coreutils in one static binary)\n\n")
	fmt.Printf("usage: sx <applet> [args]        run an applet\n")
	fmt.Printf("       sh -c '<command>'         run a command\n")
	fmt.Printf("       sx --applets              list every applet\n\n")
	fmt.Printf("applets:\n  %s\n", strings.Join(appletNames(), " "))
}
