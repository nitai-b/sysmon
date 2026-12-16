// sysmon is a small system monitor: a web dashboard (meant to be shared over
// Tailscale with `tailscale serve`) and an MCP server so agents on this
// machine can read the same stats.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const version = "0.1.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd, args := os.Args[1], os.Args[2:]
	fsFlags := flag.NewFlagSet(cmd, flag.ExitOnError)
	addr := fsFlags.String("addr", "127.0.0.1:7070", "address the dashboard listens on (serve) or the daemon to query (mcp)")
	mounts := fsFlags.String("mounts", "/", "comma-separated mount points to report disk space for")

	var err error
	switch cmd {
	case "serve":
		interval := fsFlags.Duration("interval", 5*time.Second, "how often to take a reading")
		url := fsFlags.String("url", "", "dashboard URL to hand out (default: https://<this machine's Tailscale name>)")
		fsFlags.Parse(args)
		err = serve(ctx, *addr, *interval, splitList(*mounts), *url)
	case "mcp":
		fsFlags.Parse(args)
		log.SetOutput(os.Stderr) // stdout is the MCP channel
		err = runMCP(ctx, *addr, splitList(*mounts))
	case "version", "-v", "--version":
		fmt.Println(version)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  sysmon serve [-addr 127.0.0.1:7070] [-interval 5s] [-mounts /,/home] [-url https://...]
  sysmon mcp   [-addr 127.0.0.1:7070] [-mounts /]
  sysmon version`)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
