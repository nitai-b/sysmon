package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP server is a thin client of the running `sysmon serve` daemon, which
// holds the history. If the daemon is down, get_stats falls back to taking a
// one-second reading itself.

type noArgs struct{}

type historyArgs struct {
	Minutes int `json:"minutes,omitempty" jsonschema:"how far back to look, in minutes (1-1440, default 60)"`
}

type statsOut struct {
	Source   string   `json:"source" jsonschema:"daemon, or direct if the sysmon service is not running (no history then)"`
	Snapshot Snapshot `json:"snapshot"`
}

type historyOut struct {
	Summary Summary `json:"summary"`
	// A coarse trend line: the window averaged into at most 12 points.
	Trend []Point `json:"trend"`
}

type urlOut struct {
	URL  string `json:"url"`
	Note string `json:"note"`
}

func runMCP(ctx context.Context, daemon string, mounts []string) error {
	base := "http://" + daemon
	client := &http.Client{Timeout: 3 * time.Second}
	getJSON := func(path string, v any) error {
		resp, err := client.Get(base + path)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("sysmon daemon returned %s", resp.Status)
		}
		return json.NewDecoder(resp.Body).Decode(v)
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "sysmon", Version: version}, &mcp.ServerOptions{
		Instructions: "Live and recent stats for this computer (CPU, memory, temperatures, disk, network, power, top processes). " +
			"Use get_stats for 'how is the machine doing', get_history for trends, get_dashboard_url to give the user a link they can open over Tailscale.",
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_stats",
		Description: "Current stats for this computer: CPU % (total and per core), memory, disk space, disk and network throughput, temperatures, CPU power, uptime, load and the top processes by CPU.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, statsOut, error) {
		var s Snapshot
		if err := getJSON("/api/stats", &s); err == nil {
			return nil, statsOut{Source: "daemon", Snapshot: s}, nil
		}
		col := NewCollector(mounts)
		col.Sample()
		select {
		case <-ctx.Done():
			return nil, statsOut{}, ctx.Err()
		case <-time.After(time.Second):
		}
		return nil, statsOut{Source: "direct", Snapshot: col.Sample()}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_history",
		Description: "Min/avg/max of CPU, memory, CPU temperature, power, network and disk throughput over the last N minutes (up to 24 hours), plus a 12-point trend.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in historyArgs) (*mcp.CallToolResult, historyOut, error) {
		m := in.Minutes
		if m <= 0 {
			m = 60
		}
		m = min(m, 1440)
		var full struct {
			Points  []Point `json:"points"`
			Summary Summary `json:"summary"`
		}
		q := url.Values{"minutes": {fmt.Sprint(m)}, "points": {"2000"}}
		if err := getJSON("/api/history?"+q.Encode(), &full); err != nil {
			return nil, historyOut{}, fmt.Errorf("history needs the sysmon service running (systemctl --user status sysmon): %w", err)
		}
		var trend []Point
		if err := getJSON("/api/history?"+url.Values{"minutes": {fmt.Sprint(m)}, "points": {"12"}}.Encode(), &struct {
			Points *[]Point `json:"points"`
		}{&trend}); err != nil {
			return nil, historyOut{}, err
		}
		return nil, historyOut{Summary: full.Summary, Trend: trend}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_dashboard_url",
		Description: "The URL of this computer's live stats dashboard. It opens on any device signed in to the user's Tailscale network.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, urlOut, error) {
		var s Snapshot
		u := ""
		if err := getJSON("/api/stats", &s); err == nil {
			u = s.DashboardURL
		}
		if u == "" {
			u = tailscaleURL()
		}
		return nil, urlOut{URL: u, Note: "Only reachable from devices connected to the user's Tailscale network."}, nil
	})

	return server.Run(ctx, &mcp.StdioTransport{})
}
