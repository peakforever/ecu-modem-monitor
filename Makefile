# Makefile for cross-compiling to i.MX6UL (ARM Cortex-A7 / ARMv7)

export GOTOOLCHAIN := local

GOOS := linux
GOARCH := arm
GOARM := 7
CGO_ENABLED := 0

BINARY_NAME := ecu-modem-monitor
CMD := ./cmd/ecu-modem-monitor
OUTPUT_DIR := bin
DEPLOY_FILE := $(OUTPUT_DIR)/$(BINARY_NAME)
GOCACHE ?= $(CURDIR)/.gocache

DEPLOY_HOST ?= 192.168.1.234
DEPLOY_USER ?= ecu
DEPLOY_PATH ?= /tmp
REMOTE_DEST ?= /usr/bin
SYSTEMD_DIR ?= /etc/systemd/system
SERVICE_NAME := ecu-modem-monitor.service
SERVICE_FILE := deployments/systemd/$(SERVICE_NAME)

.PHONY: all build test fmt vet clean install deploy commit help

all: build

build:
	@echo ">>> Running go mod tidy..."
	@GOCACHE=$(GOCACHE) go mod tidy
	@echo ">>> Cross-compiling for i.MX6UL ARMv7..."
	@mkdir -p $(OUTPUT_DIR)
	GOOS=$(GOOS) GOARCH=$(GOARCH) GOARM=$(GOARM) CGO_ENABLED=$(CGO_ENABLED) \
		GOTOOLCHAIN=local GOCACHE=$(GOCACHE) go build \
		-trimpath -ldflags="-s -w" \
		-o $(DEPLOY_FILE) $(CMD)
	@echo ">>> Build complete: $(DEPLOY_FILE)"
	@ls -lh $(DEPLOY_FILE)
	@file $(DEPLOY_FILE)

test:
	GOCACHE=$(GOCACHE) go test ./...

fmt:
	GOCACHE=$(GOCACHE) go fmt ./...

vet:
	GOCACHE=$(GOCACHE) go vet ./...

clean:
	@echo ">>> Cleaning build files..."
	@rm -rf $(OUTPUT_DIR) .gocache
	@echo ">>> Clean complete"

install: build
	mkdir -p $(DESTDIR)$(REMOTE_DEST)
	cp $(DEPLOY_FILE) $(DESTDIR)$(REMOTE_DEST)/$(BINARY_NAME)
	chmod 0755 $(DESTDIR)$(REMOTE_DEST)/$(BINARY_NAME)
	mkdir -p $(DESTDIR)$(SYSTEMD_DIR)
	cp $(SERVICE_FILE) $(DESTDIR)$(SYSTEMD_DIR)/$(SERVICE_NAME)
	chmod 0644 $(DESTDIR)$(SYSTEMD_DIR)/$(SERVICE_NAME)

deploy: build
	@echo ">>> Deploying to $(DEPLOY_USER)@$(DEPLOY_HOST)..."
	@if [ ! -f $(DEPLOY_FILE) ]; then \
		echo "Error: $(DEPLOY_FILE) not found"; \
		exit 1; \
	fi
	scp -O $(DEPLOY_FILE) $(SERVICE_FILE) $(DEPLOY_USER)@$(DEPLOY_HOST):$(DEPLOY_PATH)/
		ssh -t $(DEPLOY_USER)@$(DEPLOY_HOST) " \
			sudo systemctl stop $(SERVICE_NAME); \
			sudo mkdir -p $(REMOTE_DEST) $(SYSTEMD_DIR) && \
			sudo cp $(DEPLOY_PATH)/$(BINARY_NAME) $(REMOTE_DEST)/$(BINARY_NAME) && \
			sudo chmod 0755 $(REMOTE_DEST)/$(BINARY_NAME) && \
			sudo cp $(DEPLOY_PATH)/$(SERVICE_NAME) $(SYSTEMD_DIR)/$(SERVICE_NAME) && \
			sudo chmod 0644 $(SYSTEMD_DIR)/$(SERVICE_NAME) && \
			sudo systemctl daemon-reload && \
			sudo systemctl enable $(SERVICE_NAME) && \
			sudo systemctl start $(SERVICE_NAME) && \
		rm -f $(DEPLOY_PATH)/$(BINARY_NAME) $(DEPLOY_PATH)/$(SERVICE_NAME) && \
		echo 'Deploy complete' \
	"

commit: build
	@git add .
	@read -p "Commit message: " msg; \
	git commit -m "$$msg"; \
	git push origin master
	@echo ">>> Source and prebuilt binary pushed to GitHub"

help:
	@echo "Available targets:"
	@echo "  make build   - Build optimized i.MX6UL ARMv7 binary in bin/"
	@echo "  make test    - Run Go tests"
	@echo "  make deploy  - Build and deploy binary and systemd service"
	@echo "  make commit  - Build, commit all changes, and push origin/master"
	@echo "  make clean   - Remove bin/ and Go build cache"
