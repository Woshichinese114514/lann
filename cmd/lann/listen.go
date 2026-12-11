package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func cmdListen(args []string) int {
	fs := flag.NewFlagSet("listen", flag.ContinueOnError)
	var cf commonFlags
	cf.register(fs)
	count := fs.Int("count", 0, "exit after N notifications (0 = run forever)")
	backend := fs.String("notify-backend", "", "override notify backend: auto|log|exec|notify-send|toast|android")
	execCmd := fs.String("exec", "", "override notify.exec command")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	e, err := buildEnv(&cf, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		return exitUsage
	}
	defer e.Close()
	n, err := e.buildNotifier(*backend, *execCmd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		return exitUsage
	}
	eng, err := e.newEngine(n, 0, e.transport.MulticastEnabled())
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	e.log.Info("lann listening",
		"name", e.cfg.Name,
		"id", e.nodeID.Hex(),
		"port", e.transport.Port(),
		"multicast", e.transport.MulticastEnabled(),
		"interfaces", ifaceNames(e.transport.Interfaces()),
		"notifier", n.Name(),
		"security", e.securityLabel(),
		"config", e.cfgPath,
	)
	runErr := eng.Listen(ctx, *count)
	byeCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	_ = eng.SendBye(byeCtx)
	cancel()
	if runErr != nil {
		e.log.Error("listener stopped with error", "err", runErr)
		return exitTransport
	}
	e.log.Info("bye", "notifications", *count)
	return exitOK
}
