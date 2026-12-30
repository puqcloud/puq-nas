# SPDX-License-Identifier: GPL-3.0-or-later

BIN_DIR := bin
DIST_DIR := dist
VERSION ?= 0.17.0
BOOT_VERSION ?= 0.3.1
MIN_BOOT_VERSION ?= 0.1.0-dev
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

PROXMOX_HOST ?=
PROXMOX_VMID ?= 4000
PROXMOX_USB_IMG ?= /mnt/pve/SSD/puqnas-test/boot-usb.img
USB ?=

LDFLAGS := -s -w \
	-X github.com/puqcloud/puq-nas/internal/version.OSVersion=$(VERSION) \
	-X github.com/puqcloud/puq-nas/internal/version.BootVersion=$(BOOT_VERSION) \
	-X github.com/puqcloud/puq-nas/internal/version.MinBootVersion=$(MIN_BOOT_VERSION) \
	-X github.com/puqcloud/puq-nas/internal/version.Commit=$(COMMIT) \
	-X github.com/puqcloud/puq-nas/internal/version.BuildDate=$(BUILD_DATE)

.PHONY: help check test-go test-web build-go build-web build-dev-bundle build-boot-usb build-boot-usb-full flash-usb deploy-proxmox build clean

help:
	@echo "PUQ-NAS build targets:"
	@echo "  make check               - Run repository compliance checks (English-only, Clean-Room, GPLv3)"
	@echo "  make test-go             - Run Go vet and unit tests"
	@echo "  make test-web            - Run frontend Vitest unit tests"
	@echo "  make build-web           - Typecheck, build Vue 3 SPA, and sync into internal/webui/dist"
	@echo "  make build-go            - Build puqnasd, puqnas-installer, and puqnas-usb"
	@echo "  make build-dev-bundle    - Build rootless dev .puqos OS bundle in dist/"
	@echo "  make build-boot-usb      - Build rootless Read-Only Boot USB image (dist/puq-nas-boot-usb-<boot-version>-amd64.img + dist/boot-usb.img)"
	@echo "  make build-boot-usb-full - Build Boot USB image with embedded .puqos bundle (dist/puq-nas-boot-usb-<boot-version>-os-<version>-amd64-full.img + dist/boot-usb-full.img)"
	@echo "  make flash-usb           - Build and flash Boot USB + OS bundle to USB=<dev> (or list drives)"
	@echo "  make deploy-proxmox      - Upload boot-usb.img to PROXMOX_HOST and restart PROXMOX_VMID"
	@echo "  make build               - Run check, build-web, and build-go"
	@echo "  make clean               - Remove build artifacts"

check:
	./scripts/check-compliance.sh

test-go:
	go vet ./...
	go test -race ./...

test-web:
	cd web && npm test

test-prerelease: check test-go test-web

build-web:
	cd web && npm run typecheck && VITE_APP_VERSION="$(VERSION)" npm run build
	find internal/webui/dist -mindepth 1 ! -name '.gitkeep' -delete
	cp -r web/dist/* internal/webui/dist/

build-go:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnasd ./cmd/puqnasd
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-system ./cmd/puqnas-system
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-gateway ./cmd/puqnas-gateway
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-storage ./cmd/puqnas-storage
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-jobs ./cmd/puqnas-jobs
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-monitor ./cmd/puqnas-monitor
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-apps ./cmd/puqnas-apps
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-vm ./cmd/puqnas-vm
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-hello-app ./cmd/puqnas-hello-app
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-core ./cmd/puqnas-core
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-installer ./cmd/puqnas-installer
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqnas-usb ./cmd/puqnas-usb
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/puqctl ./cmd/puqctl

build-dev-bundle: build-web build-go
	@mkdir -p $(DIST_DIR)
	python3 ./build/rootfs/build-dev-bundle.py --version $(VERSION) --min-boot-version $(MIN_BOOT_VERSION) --output $(DIST_DIR)/puqnas-$(VERSION)-amd64.puqos

build-boot-usb: build-web
	@mkdir -p $(DIST_DIR)
	python3 ./build/boot-usb/build-boot-usb.py --output $(DIST_DIR)/puq-nas-boot-usb-$(BOOT_VERSION)-amd64.img --version $(VERSION) --boot-version $(BOOT_VERSION)
	ln -sf puq-nas-boot-usb-$(BOOT_VERSION)-amd64.img $(DIST_DIR)/boot-usb.img

build-boot-usb-full: build-dev-bundle
	@mkdir -p $(DIST_DIR)
	python3 ./build/boot-usb/build-boot-usb.py --output $(DIST_DIR)/puq-nas-boot-usb-$(BOOT_VERSION)-os-$(VERSION)-amd64-full.img --version $(VERSION) --boot-version $(BOOT_VERSION) --os-bundle $(DIST_DIR)/puqnas-$(VERSION)-amd64.puqos
	ln -sf puq-nas-boot-usb-$(BOOT_VERSION)-os-$(VERSION)-amd64-full.img $(DIST_DIR)/boot-usb-full.img

flash-usb:
	./scripts/flash-usb.sh $(if $(USB),--device $(USB),--list) --version $(VERSION) --boot-version $(BOOT_VERSION)

deploy-proxmox:
	@test -n "$(PROXMOX_HOST)" || (echo "Set PROXMOX_HOST=<user@host> to deploy" >&2; exit 1)
	ssh "$(PROXMOX_HOST)" "qm stop $(PROXMOX_VMID) || true"
	scp "$(DIST_DIR)/boot-usb.img" "$(PROXMOX_HOST):$(PROXMOX_USB_IMG)"
	ssh "$(PROXMOX_HOST)" "qm start $(PROXMOX_VMID)"

build: check build-web build-go

clean:
	rm -rf $(BIN_DIR) $(DIST_DIR) web/dist
	find internal/webui/dist -mindepth 1 ! -name '.gitkeep' -delete
