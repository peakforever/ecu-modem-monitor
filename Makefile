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

DEPLOY_HOST ?= 192.168.1.234
DEPLOY_USER ?= ecu
DEPLOY_PORT ?= 22
DEPLOY_SSH := ssh -p $(DEPLOY_PORT) $(DEPLOY_USER)@$(DEPLOY_HOST)
DEPLOY_SCP := scp -P $(DEPLOY_PORT)
REMOTE_TMP_DIR ?= /tmp/ecu-modem-monitor-deploy
SERVICE := modem-monitor.service

.PHONY: build build-arm test fmt vet clean install deploy deploy-check package-check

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

deploy: build-arm deploy-check
	$(DEPLOY_SSH) "mkdir -p $(REMOTE_TMP_DIR)"
	$(DEPLOY_SCP) $(ARM_BINARY) $(DEPLOY_USER)@$(DEPLOY_HOST):$(REMOTE_TMP_DIR)/$(BINARY)
	$(DEPLOY_SCP) deployments/systemd/$(SERVICE) $(DEPLOY_USER)@$(DEPLOY_HOST):$(REMOTE_TMP_DIR)/$(SERVICE)
	$(DEPLOY_SSH) "sudo install -m 0755 $(REMOTE_TMP_DIR)/$(BINARY) $(INSTALL_DIR)/$(BINARY) && \
		sudo install -m 0644 $(REMOTE_TMP_DIR)/$(SERVICE) $(SYSTEMD_DIR)/$(SERVICE) && \
		sudo systemctl daemon-reload && \
		sudo systemctl enable $(SERVICE) && \
		sudo systemctl restart $(SERVICE) && \
		rm -rf $(REMOTE_TMP_DIR) && \
		sudo systemctl --no-pager --full status $(SERVICE)"

deploy-check: package-check
	@test -n "$(DEPLOY_HOST)" || (echo "DEPLOY_HOST is required"; exit 1)
	@command -v ssh >/dev/null
	@command -v scp >/dev/null

package-check:
	test -f go.mod
	test -f cmd/ecu-modem-monitor/main.go
	test -f configs/mobile-wan.example.json
	test -f deployments/systemd/modem-monitor.service
