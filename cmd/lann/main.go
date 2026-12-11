package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"lann/internal/config"
	"lann/internal/version"
)

const (
	exitOK        = 0
	exitUsage     = 2
	exitSecurity  = 3
	exitNoAck     = 4
	exitNotify    = 5
	exitTransport = 6
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return exitUsage
	}
	switch args[0] {
	case "send":
		return cmdSend(args[1:])
	case "listen":
		return cmdListen(args[1:])
	case "discover":
		return cmdDiscover(args[1:])
	case "doctor":
		return cmdDoctor(args[1:])
	case "web":
		return cmdWeb(args[1:])
	case "config":
		return cmdConfig(args[1:])
	case "setup":
		return cmdSetup(args[1:])
	case "version", "--version", "-v":
		fmt.Printf("lann %s (commit %s, built %s)\n", version.Version, version.Commit, version.Date)
		fmt.Printf("go: %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return exitOK
	case "help", "--help", "-h":
		usage(os.Stdout)
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "lann: unknown command %q\n", args[0])
		usage(os.Stderr)
		return exitUsage
	}
}

func usage(w io.Writer) {
	lines := []string{
		"lann - LAN notifications over UDP",
		"",
		"usage:",
		"  lann send --to <name|ip[:port]> --title <t> [--body <b>] [flags]",
		"  lann listen [--count N] [flags]",
		"  lann discover [--timeout 3s] [--json] [--debug]",
		"  lann doctor [--json]",
		"  lann web [--addr 127.0.0.1:8787]",
		"  lann config init|show|example",
		"  lann setup windows-appid",
		"  lann version",
		"",
		"common flags:",
		"  --config PATH  --port N  --group ADDR  --interface NAME  --peer IP[:PORT]",
		"  --key-file PATH  --state-dir DIR  --no-multicast",
		"  --log-level debug|info|warn|error  --log-format text|json  --log-file PATH",
		"",
		"exit codes: 0 ok, 2 usage/config, 3 security, 4 no ack, 5 notify, 6 transport",
	}
	fmt.Fprintln(w, strings.Join(lines, "\n"))
}

func cmdConfig(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "config: expected init, show or example")
		return exitUsage
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "init":
		fs := flag.NewFlagSet("config init", flag.ContinueOnError)
		var cf commonFlags
		cf.register(fs)
		force := fs.Bool("force", false, "overwrite an existing config file")
		if err := fs.Parse(rest); err != nil {
			return exitUsage
		}
		path, err := config.DefaultPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			return exitUsage
		}
		if cf.configPath != "" {
			path = cf.configPath
		}
		if _, statErr := os.Stat(path); statErr == nil && !*force {
			fmt.Fprintf(os.Stderr, "config: %s already exists (use --force)\n", path)
			return exitUsage
		}
		if err := config.Save(path, config.Defaults()); err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			return exitUsage
		}
		fmt.Printf("wrote %s\n", path)
		return exitOK
	case "show":
		fs := flag.NewFlagSet("config show", flag.ContinueOnError)
		var cf commonFlags
		cf.register(fs)
		if err := fs.Parse(rest); err != nil {
			return exitUsage
		}
		cfg, path, err := config.Load(cf.configPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			return exitUsage
		}
		cf.apply(&cfg)
		if err := cfg.Validate(); err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			return exitUsage
		}
		fmt.Fprintf(os.Stderr, "# effective config from %s\n", path)
		if err := printJSON(os.Stdout, cfg); err != nil {
			return exitUsage
		}
		return exitOK
	case "example":
		if err := printJSON(os.Stdout, config.Defaults()); err != nil {
			return exitUsage
		}
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "config: unknown subcommand %q\n", sub)
		return exitUsage
	}
}

func cmdSetup(args []string) int {
	if len(args) == 0 || args[0] != "windows-appid" {
		fmt.Fprintln(os.Stderr, "setup: expected windows-appid")
		return exitUsage
	}
	return setupWindowsAppID()
}
