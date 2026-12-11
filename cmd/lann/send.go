package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"lann/internal/discovery"
	"lann/internal/engine"
)

type sendJSON struct {
	Target    string `json:"target"`
	Addr      string `json:"addr"`
	Name      string `json:"name,omitempty"`
	MsgID     string `json:"msg_id,omitempty"`
	Acked     bool   `json:"acked"`
	Status    string `json:"status,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Attempts  int    `json:"attempts,omitempty"`
	Error     string `json:"error,omitempty"`
}

// batchJSON summarises a --repeat run.
type batchJSON struct {
	Target     string  `json:"target"`
	Addr       string  `json:"addr"`
	Total      int     `json:"total"`
	Acked      int     `json:"acked"`
	Failed     int     `json:"failed"`
	WaitACK    bool    `json:"wait_ack"`
	ElapsedMS  int64   `json:"elapsed_ms"`
	RatePerSec float64 `json:"rate_per_sec"`
	P50MS      float64 `json:"p50_ms,omitempty"`
	P95MS      float64 `json:"p95_ms,omitempty"`
	FirstError string  `json:"first_error,omitempty"`
}

func cmdSend(args []string) int {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	var cf commonFlags
	cf.register(fs)
	to := fs.String("to", "", "target peer name or ip[:port]")
	title := fs.String("title", "", "notification title ({n} = index, {total} = count)")
	body := fs.String("body", "", "notification body ({n} and {total} are expanded)")
	level := fs.String("level", "info", "notification level: info|warn|error")
	tag := fs.String("tag", "", "optional tag")
	wait := fs.Duration("wait", 5*time.Second, "wait for an ACK per message; 0 = fire and forget")
	repeat := fs.Int("repeat", 1, "send N notifications")
	rate := fs.Float64("rate", 0, "messages per second when --repeat > 1 (0 = unthrottled)")
	asJSON := fs.Bool("json", false, "print a JSON result")
	discoverFor := fs.Duration("discover-timeout", 1500*time.Millisecond, "peer lookup window when --to is a name")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *to == "" || (*title == "" && *body == "") {
		fmt.Fprintln(os.Stderr, "send: --to and --title/--body are required")
		return exitUsage
	}
	switch *level {
	case "info", "warn", "error":
	default:
		fmt.Fprintln(os.Stderr, "send: --level must be info, warn or error")
		return exitUsage
	}
	if *repeat < 1 || *repeat > 100000 {
		fmt.Fprintln(os.Stderr, "send: --repeat must be between 1 and 100000")
		return exitUsage
	}
	if *rate < 0 || *rate > 100000 {
		fmt.Fprintln(os.Stderr, "send: --rate must be between 0 and 100000")
		return exitUsage
	}
	e, err := buildEnv(&cf, true)
	if err != nil {
		fmt.Fprintln(os.Stderr, "send:", err)
		return exitUsage
	}
	defer e.Close()
	n, err := e.buildNotifier("log", "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "send:", err)
		return exitUsage
	}
	eng, err := e.newEngine(n, *wait, e.transport.MulticastCapable())
	if err != nil {
		fmt.Fprintln(os.Stderr, "send:", err)
		return exitUsage
	}
	// Total time budget: pacing + one ACK wait per message.
	budget := 60 * time.Second
	if *rate > 0 && *repeat > 1 {
		budget += time.Duration(float64(*repeat) / *rate * float64(time.Second))
	}
	if *wait > 0 {
		budget += *wait * time.Duration(*repeat)
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	runner := eng.Start(ctx)
	defer runner.Stop()

	peer, resolveErr := eng.ResolvePeer(*to)
	if resolveErr != nil {
		e.log.Info("looking for peer", "target", *to, "timeout", discoverFor.String())
		timer := time.NewTimer(*discoverFor)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
		peer, resolveErr = eng.ResolvePeer(*to)
	}
	if resolveErr != nil {
		logPeers(e.log, eng.Peers())
		fmt.Fprintf(os.Stderr, "send: %v\n", resolveErr)
		return exitUsage
	}

	if *repeat == 1 {
		return sendOnce(ctx, eng, peer, *title, *body, *level, *tag, *wait, *asJSON, *to)
	}
	summary, batchErr := sendBatch(ctx, eng, peer, *title, *body, *level, *tag, *repeat, *rate, *wait)
	if *asJSON {
		if err := printJSON(os.Stdout, summary); err != nil {
			return exitUsage
		}
	} else {
		fmt.Printf("sent %d -> %s: acked=%d failed=%d elapsed=%dms rate=%.0f/s",
			summary.Total, peerLabel(peer), summary.Acked, summary.Failed, summary.ElapsedMS, summary.RatePerSec)
		if summary.WaitACK {
			fmt.Printf(" p50=%.2fms p95=%.2fms", summary.P50MS, summary.P95MS)
		}
		fmt.Println()
		if summary.FirstError != "" {
			fmt.Fprintf(os.Stderr, "first error: %s\n", summary.FirstError)
			if errors.Is(batchErr, engine.ErrNoAck) {
				fmt.Fprintln(os.Stderr, "hint: the receiver is probably not running on that address/port; check 'lann listen', firewall UDP, and that both sides use the same key")
			}
		}
	}
	if batchErr != nil {
		return exitCodeFor(batchErr)
	}
	return exitOK
}

func sendOnce(ctx context.Context, eng *engine.Engine, peer discovery.Peer, title, body, level, tag string, wait time.Duration, asJSON bool, target string) int {
	res, sendErr := eng.SendNotify(ctx, peer, title, body, level, tag, wait > 0)
	out := sendJSON{
		Target:   target,
		Addr:     peer.Addr.String(),
		Name:     peer.Name,
		MsgID:    res.MsgID.Hex(),
		Acked:    res.Acked,
		Status:   res.ACK.Status,
		Attempts: res.Attempts,
	}
	if res.Acked {
		out.LatencyMS = res.Latency.Milliseconds()
	}
	if sendErr != nil {
		out.Error = sendErr.Error()
	}
	if asJSON {
		if err := printJSON(os.Stdout, out); err != nil {
			return exitUsage
		}
	} else if sendErr == nil {
		fmt.Printf("sent %q -> %s ack=%s in %dms (attempts %d)\n",
			firstNonEmpty(title, body), peerLabel(peer), out.Status, out.LatencyMS, out.Attempts)
	} else {
		fmt.Fprintf(os.Stderr, "send: %s -> %s: %v\n", firstNonEmpty(title, body), peerLabel(peer), sendErr)
		if errors.Is(sendErr, engine.ErrNoAck) {
			fmt.Fprintln(os.Stderr, "hint: the receiver is probably not running on that address/port; check 'lann listen', firewall UDP, and that both sides use the same key")
		}
	}
	if sendErr != nil {
		return exitCodeFor(sendErr)
	}
	return exitOK
}

// sendBatch sends repeat notifications, optionally paced, and returns a summary.
func sendBatch(ctx context.Context, eng *engine.Engine, peer discovery.Peer, title, body, level, tag string, repeat int, rate float64, wait time.Duration) (batchJSON, error) {
	summary := batchJSON{
		Target:  peerLabel(peer),
		Addr:    peer.Addr.String(),
		Total:   repeat,
		WaitACK: wait > 0,
	}
	latencies := make([]time.Duration, 0, repeat)
	var firstErr error
	start := time.Now()
	for i := 1; i <= repeat; i++ {
		if ctx.Err() != nil {
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			break
		}
		if i > 1 && rate > 0 {
			interval := time.Duration(float64(time.Second) / rate)
			if interval > 0 {
				timer := time.NewTimer(interval)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
				}
			}
		}
		t := expandTemplate(title, i, repeat)
		b := expandTemplate(body, i, repeat)
		res, err := eng.SendNotify(ctx, peer, t, b, level, tag, wait > 0)
		if err != nil {
			summary.Failed++
			if firstErr == nil {
				firstErr = err
				summary.FirstError = err.Error()
			}
			continue
		}
		if wait > 0 {
			if res.Acked {
				summary.Acked++
				latencies = append(latencies, res.Latency)
			} else {
				summary.Failed++
			}
		}
	}
	elapsed := time.Since(start)
	summary.ElapsedMS = elapsed.Milliseconds()
	if elapsed > 0 {
		summary.RatePerSec = float64(repeat) / elapsed.Seconds()
	}
	if len(latencies) > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		summary.P50MS = float64(latencies[(len(latencies)-1)*50/100].Microseconds()) / 1000
		summary.P95MS = float64(latencies[(len(latencies)-1)*95/100].Microseconds()) / 1000
	}
	if !summary.WaitACK {
		summary.Acked = 0
	}
	return summary, firstErr
}

// expandTemplate substitutes {n} and {total}; unknown braces are left alone.
func expandTemplate(s string, n, total int) string {
	if !strings.Contains(s, "{") {
		return s
	}
	s = strings.ReplaceAll(s, "{n}", strconv.Itoa(n))
	s = strings.ReplaceAll(s, "{total}", strconv.Itoa(total))
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func peerLabel(p discovery.Peer) string {
	if p.Name != "" && p.Name != p.Addr.String() {
		return p.Name + " (" + p.Addr.String() + ")"
	}
	return p.Addr.String()
}
