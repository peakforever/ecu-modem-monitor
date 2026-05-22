BINARY := modem-monitor
CMD := ./cmd/ecu-modem-monitor
BUILD_DIR := build
HOST_BINARY := $(BUILD_DIR)/$(BINARY)
ARM_BINARY := $(BUILD_DIR)/$(BINARY)-linux-armv7
INSTALL_DIR ?= /usr/bin
SYSTEMD_DIR ?= /etc/systemd/system
CONFIG_DIR ?= /etc/ecu
GOCACHE ?= $(CURDIR)/.gocache

GO ?= go
GOFLAGS ?=

.PHONY: build build-arm test fmt vet clean install package-check

build:
	GOCACHE=$(GOCACHE) $(GO) build $(GOFLAGS) -o $(HOST_BINARY) $(CMD)

build-arm:
	GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 GOCACHE=$(GOCACHE) $(GO) build $(GOFLAGS) -o $(ARM_BINARY) $(CMD)

test:
	GOCACHE=$(GOCACHE) $(GO) test $(GOFLAGS) ./...

fmt:
	GOCACHE=$(GOCACHE) $(GO) fmt ./...

vet:
	GOCACHE=$(GOCACHE) $(GO) vet $(GOFLAGS) ./...

clean:
	rm -rf $(BUILD_DIR) .gocache

install: build package-check
	install -d $(DESTDIR)$(INSTALL_DIR)
	install -m 0755 $(HOST_BINARY) $(DESTDIR)$(INSTALL_DIR)/$(BINARY)
	install -d $(DESTDIR)$(SYSTEMD_DIR)
	install -m 0644 deployments/systemd/modem-monitor.service $(DESTDIR)$(SYSTEMD_DIR)/modem-monitor.service
	install -d $(DESTDIR)$(CONFIG_DIR)
	install -m 0644 configs/mobile-wan.example.json $(DESTDIR)$(CONFIG_DIR)/mobile-wan.example.json

package-check:
	test -f go.mod
	test -f cmd/ecu-modem-monitor/main.go
	test -f configs/mobile-wan.example.json
	test -f deployments/systemd/modem-monitor.service
