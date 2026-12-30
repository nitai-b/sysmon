# sysmon

A small system monitor for this machine, written in Go (~9 MB binary, ~16 MB RAM).

- **Dashboard**: live tiles, 1h/6h/24h history graphs, top processes and temperatures.
  It listens on `127.0.0.1:7070` only; `tailscale serve` shares it with your tailnet at
  `https://<machine>.<tailnet>.ts.net`.
- **MCP server** (`sysmon mcp`): gives agents `get_stats`, `get_history` and
  `get_dashboard_url`. It reads from the running service; if the service is down,
  `get_stats` takes a reading itself.

Stats come straight from `/proc` and `/sys`: CPU (total and per core), memory and swap,
disk space, disk and network throughput (physical devices only), hwmon temperatures,
Intel RAPL CPU power, load, uptime and the top processes. History is kept in memory
for 24 hours (lost on restart).

## Install

```bash
make install          # builds, installs ~/.local/bin/sysmon and the systemd user service
loginctl enable-linger  # run the service at boot, before you log in
tailscale serve --bg 7070
```

Register the MCP server with an agent client as a stdio server running `sysmon mcp`, for example:

```bash
claude mcp add sysmon -- ~/.local/bin/sysmon mcp
```

## API

- `GET /api/stats`: the latest reading
- `GET /api/history?minutes=60&points=300`: points averaged to at most `points`, plus a min/avg/max summary
- `GET /healthz`

## CPU power (optional)

The RAPL energy counter is root-only by default, so the power tile shows "–".
To let sysmon read it:

```bash
echo 'z /sys/class/powercap/intel-rapl:0/energy_uj 0444 - - -' | sudo tee /etc/tmpfiles.d/rapl.conf
sudo systemd-tmpfiles --create /etc/tmpfiles.d/rapl.conf
systemctl --user restart sysmon
```

The kernel restricts this counter because precise power readings can, in theory, leak
information about other programs' work (CVE-2020-8694). On a personal machine that's
usually an acceptable trade-off.

## License

[MIT](LICENSE)
