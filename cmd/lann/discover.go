package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"text/tabwriter"
	"time"

	"lann/internal/discovery"
	"lann/internal/transport"
)

func cmdDiscover(args []string) int {
	fs := flag.NewFlagSet("discover", flag.ContinueOnError)
	var cf commonFlags
	cf.register(fs)
	timeout := fs.Duration("timeout", 3*time.Second, "how long to listen for peers")
	asJSON := fs.Bool("json", false, "print JSON")
	debug := fs.Bool("debug", false, "print interface and multicast diagnostics")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	e, err := buildEnv(&cf, true)
	if err != nil {
		fmt.Fprintln(os.Stderr, "discover:", err)
		return exitUsage
	}
	defer e.Close()
	n, err := e.buildNotifier("log", "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "discover:", err)
		return exitUsage
	}
	eng, err := e.newEngine(n, 0, e.transport.MulticastCapable())
	if err != nil {
		fmt.Fprintln(os.Stderr, "discover:", err)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	runner := eng.Start(ctx)
	<-ctx.Done()
	runner.Stop()
	peers := eng.Peers()
	statics := eng.Statics()
	if *asJSON {
		payload := map[string]any{
			"peers":     peers,
			"statics":   statics,
			"multicast": e.transport.MulticastEnabled(),
			"port":      e.transport.MulticastPort(),
		}
		if *debug {
			payload["interfaces"] = e.transport.Interfaces()
		}
		if err := printJSON(os.Stdout, payload); err != nil {
			return exitUsage
		}
		return exitOK
	}
	if *debug {
		fmt.Printf("port=%d multicast=%v group=%s\n", e.transport.Port(), e.transport.MulticastEnabled(), e.transport.Group())
		for _, i := range e.transport.Interfaces() {
			fmt.Printf("iface %-12s ipv4=%-15s index=%-3d multicast=%-5v joined=%-5v virtual=%v\n",
				i.Name, i.IPv4, i.Index, i.Multicast, i.Joined, i.Virtual)
		}
	}
	fmt.Printf("peers: %d (port %d, multicast %v)\n", len(peers), e.transport.MulticastPort(), e.transport.MulticastEnabled())
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  NAME\tADDR\tSOURCE\tIFACE\tSEEN")
	for _, p := range peers {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", p.Name, p.Addr, p.Source, p.Iface, p.LastSeen.Format("15:04:05"))
	}
	unseen := 0
	for _, s := range statics {
		if s.Seen {
			continue
		}
		unseen++
		fmt.Fprintf(tw, "  %s\t%s\tstatic\t-\tsilent\n", "(pending)", s.Addr)
	}
	_ = tw.Flush()
	if unseen > 0 {
		fmt.Printf("static peers not heard from: %d\n", unseen)
	}
	if len(peers) == 0 {
		fmt.Println("hint: multicast may be blocked; add --peer <ip[:port]> for unicast discovery")
	}
	return exitOK
}

func logPeers(log *slog.Logger, peers []discovery.Peer) {
	if len(peers) == 0 {
		log.Info("no peers known; run lann discover or add --peer")
		return
	}
	for _, p := range peers {
		log.Info("known peer", "name", p.Name, "addr", p.Addr, "source", p.Source)
	}
}

func logInterfaces(log *slog.Logger, infos []transport.IfaceInfo) {
	for _, i := range infos {
		log.Debug("interface", "name", i.Name, "ipv4", i.IPv4.String(), "joined", i.Joined, "virtual", i.Virtual)
	}
}
