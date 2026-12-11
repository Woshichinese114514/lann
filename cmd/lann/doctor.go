package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"runtime"
	"text/tabwriter"
	"time"

	"lann/internal/clock"
	"lann/internal/config"
	"lann/internal/engine"
	"lann/internal/notifier"
	"lann/internal/proto"
	"lann/internal/transport"
	"lann/internal/version"
)

type doctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	var cf commonFlags
	cf.register(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	probe := fs.Bool("probe-static", true, "probe configured static peers")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	cfg, path, err := config.Load(cf.configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "doctor:", err)
		return exitUsage
	}
	cf.apply(&cfg)
	checks := []doctorCheck{
		{Name: "binary", OK: true, Detail: version.Version + " " + runtime.GOOS + "/" + runtime.GOARCH},
	}
	if err := cfg.Validate(); err != nil {
		checks = append(checks, doctorCheck{Name: "config", Detail: err.Error(), Hint: "fix the config file or pass --config"})
		reportChecks(checks, *asJSON)
		return exitUsage
	}
	checks = append(checks, doctorCheck{Name: "config", OK: true, Detail: path + " name=" + cfg.Name})

	log, closeLog, err := newLogger(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "doctor:", err)
		return exitUsage
	}
	defer closeLog()

	nodeID, err := resolveNodeID(cfg, cf.stateDir)
	if err != nil {
		checks = append(checks, doctorCheck{Name: "node id", Detail: err.Error()})
	} else {
		checks = append(checks, doctorCheck{Name: "node id", OK: true, Detail: nodeID.Hex()})
	}
	signer, require, keyPath, err := resolveSigner(cfg, log)
	keyDetail := "mode=" + cfg.Security.Mode + " path=" + keyPath
	if err != nil {
		checks = append(checks, doctorCheck{Name: "key", Detail: err.Error()})
	} else {
		checks = append(checks, doctorCheck{Name: "key", OK: true, Detail: keyDetail + " signed=" + boolLabel(require && signer != nil)})
	}

	group, err := netip.ParseAddr(cfg.Network.Group)
	if err != nil {
		checks = append(checks, doctorCheck{Name: "group", Detail: err.Error()})
		reportChecks(checks, *asJSON)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	tr, trErr := transport.Open(ctx, transport.Options{
		Port:         cfg.Network.Port,
		Group:        group,
		MaxFrame:     cfg.Network.MaxFrame,
		Interfaces:   cfg.Network.Interfaces,
		Exclude:      cfg.Network.ExcludeInterfaces,
		MulticastTTL: cfg.Network.MulticastTTL,
	}, log)
	cancel()
	if trErr != nil {
		checks = append(checks, doctorCheck{Name: "udp bind", Detail: trErr.Error(), Hint: "choose another port with --port"})
		reportChecks(checks, *asJSON)
		return exitTransport
	}
	defer tr.Close()
	checks = append(checks, doctorCheck{Name: "udp bind", OK: true, Detail: fmt.Sprintf(":%d", tr.Port())})
	if i := tr.Interfaces(); len(i) == 0 {
		checks = append(checks, doctorCheck{Name: "interfaces", Detail: "no matching interface", Hint: "use --interface NAME or check that a LAN interface is up"})
	} else {
		joined := 0
		for _, info := range i {
			if info.Joined {
				joined++
			}
		}
		detail := fmt.Sprintf("%d selected, %d joined multicast", len(i), joined)
		hint := ""
		if joined == 0 {
			hint = "multicast unavailable: use static peers (--peer) or --interface"
		}
		checks = append(checks, doctorCheck{Name: "interfaces", OK: joined > 0, Detail: detail, Hint: hint})
	}

	n, nerr := notifier.New(cfg.Notify.Backend, notifier.ExecRunner{Timeout: 15 * time.Second}, cfg.Notify.Exec, log)
	if nerr != nil {
		checks = append(checks, doctorCheck{Name: "notifier", Detail: nerr.Error(), Hint: "set notify.backend=log to silence"})
	} else {
		hint := ""
		if n.Name() == "log" {
			hint = "no desktop notifier available; notifications go to the log"
		}
		checks = append(checks, doctorCheck{Name: "notifier", OK: true, Detail: n.Name(), Hint: hint})
	}

	if cfg.Notify.Backend == config.BackendAndroid || notifier.BridgeConfigExists() {
		ok, detail := notifier.AndroidBridgeStatus()
		row := doctorCheck{Name: "android bridge", OK: ok, Detail: detail}
		if !ok {
			row.Hint = "start the dsh-go app so lann can post to the Android notification shade"
			// Only a configured android backend makes an unreachable bridge fail.
			row.OK = cfg.Notify.Backend != config.BackendAndroid
		}
		checks = append(checks, row)
	}

	if *probe && len(cfg.Peers) > 0 {
		peers, perr := cfg.PeerAddrs()
		if perr != nil {
			checks = append(checks, doctorCheck{Name: "static peers", Detail: perr.Error()})
		} else {
			seen := probeStatics(tr, cfg, nodeID, require, peers, log)
			ok := seen == len(peers)
			hint := ""
			if !ok {
				hint = "check the address/port, firewall and that the peer runs lann listen"
			}
			checks = append(checks, doctorCheck{Name: "static peers", OK: ok,
				Detail: fmt.Sprintf("%d/%d answered a unicast DISCOVER", seen, len(peers)), Hint: hint})
		}
	}

	switch runtime.GOOS {
	case "windows":
		checks = append(checks, doctorCheck{Name: "platform", OK: true,
			Detail: "toast via PowerShell; AppID Lann.Notify",
			Hint:   "run lann setup windows-appid, and allow UDP " + fmt.Sprint(cfg.Network.Port) + " in the firewall"})
	case "linux":
		checks = append(checks, doctorCheck{Name: "platform", OK: true,
			Detail: "android bridge when reachable, notify-send when available, otherwise log",
			Hint:   "headless hosts (no D-Bus) will only log"})
	default:
		checks = append(checks, doctorCheck{Name: "platform", OK: true,
			Detail: runtime.GOOS + ": log fallback only",
			Hint:   "add a platform adapter behind notifier.Notifier"})
	}
	reportChecks(checks, *asJSON)
	for _, c := range checks {
		if !c.OK {
			return exitTransport
		}
	}
	return exitOK
}

func probeStatics(tr *transport.UDPTransport, cfg config.Config, nodeID proto.SenderID, require bool, peers []netip.AddrPort, log *slog.Logger) int {
	eng := engine.New(engine.Deps{
		Transport: tr,
		Notifier:  notifier.NewLog(log),
		Clock:     clock.Real{},
		Log:       log,
	}, engine.Options{
		SenderID:      nodeID,
		NodeName:      cfg.Name,
		ListenPort:    tr.Port(),
		Multicast:     tr.MulticastEnabled(),
		RequireSign:   require,
		Heartbeat:     cfg.Discovery.Heartbeat.Duration,
		PeerTTL:       cfg.Discovery.PeerTTL.Duration,
		ProbeCount:    0,
		ProbeInterval: cfg.Discovery.ProbeInterval.Duration,
		StaticPeers:   peers,
		MinLevel:      "info",
		DedupeTTL:     cfg.Security.DedupeTTL.Duration,
		ReplayWindow:  cfg.Security.ReplayWindow.Duration,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r := eng.Start(ctx)
	for _, p := range peers {
		_ = eng.SendDiscover(ctx, p, false)
	}
	time.Sleep(800 * time.Millisecond)
	r.Stop()
	seen := 0
	for _, s := range eng.Statics() {
		if s.Seen {
			seen++
		}
	}
	return seen
}

func reportChecks(checks []doctorCheck, asJSON bool) {
	if asJSON {
		_ = printJSON(os.Stdout, checks)
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	for _, c := range checks {
		status := "ok"
		if !c.OK {
			status = "FAIL"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", status, c.Name, c.Detail)
		if c.Hint != "" {
			fmt.Fprintf(tw, "\t\t%s\n", c.Hint)
		}
	}
	_ = tw.Flush()
}

func boolLabel(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}
