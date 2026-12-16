package main

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFS embed.FS

func serve(ctx context.Context, addr string, interval time.Duration, mounts []string, url string) error {
	if url == "" {
		url = tailscaleURL()
	}
	col := NewCollector(mounts)
	hist := NewHistory(int(24 * time.Hour / interval))

	// Prime the counters so the first stored sample has real rates.
	col.Sample()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s := col.Sample()
				s.DashboardURL = url
				hist.Add(s)
			}
		}
	}()

	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /api/stats", func(w http.ResponseWriter, r *http.Request) {
		s := hist.Latest()
		if s.Time.IsZero() {
			http.Error(w, "warming up, try again in a few seconds", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, s)
	})
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		minutes := intParam(r, "minutes", 60, 1, 24*60)
		points := intParam(r, "points", 300, 1, 2000)
		pts := hist.Since(time.Now().Add(-time.Duration(minutes)*time.Minute), points)
		writeJSON(w, map[string]any{
			"interval_sec": interval.Seconds(),
			"points":       pts,
			"summary":      summarize(minutes, pts),
		})
	})

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()
	log.Printf("sysmon listening on http://%s (dashboard url: %s)", addr, url)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func intParam(r *http.Request, name string, def, lo, hi int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return def
	}
	return int(clamp(float64(v), float64(lo), float64(hi)))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

// tailscaleURL guesses the dashboard address from this machine's Tailscale
// name, for use with `tailscale serve` (HTTPS on 443). Empty if Tailscale is
// not available.
func tailscaleURL() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tailscale", "status", "--json", "--peers=false").Output()
	if err != nil {
		return ""
	}
	var st struct {
		Self struct{ DNSName string }
	}
	if json.Unmarshal(out, &st) != nil || st.Self.DNSName == "" {
		return ""
	}
	return "https://" + strings.TrimSuffix(st.Self.DNSName, ".")
}
