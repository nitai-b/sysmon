BIN := sysmon
PREFIX := $(HOME)/.local/bin

.PHONY: build install uninstall test

build:
	go build -trimpath -ldflags="-s -w" -o $(BIN) .

test:
	go vet ./...

# Install the binary and the systemd user service, then (re)start it.
install: build
	install -Dm755 $(BIN) $(PREFIX)/$(BIN)
	install -Dm644 sysmon.service $(HOME)/.config/systemd/user/sysmon.service
	systemctl --user daemon-reload
	systemctl --user enable sysmon.service
	systemctl --user restart sysmon.service

uninstall:
	-systemctl --user disable --now sysmon.service
	rm -f $(PREFIX)/$(BIN) $(HOME)/.config/systemd/user/sysmon.service
	systemctl --user daemon-reload
