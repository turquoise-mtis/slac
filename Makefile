.PHONY: install build check generate fmt lint lint-fix test cover launchd-install launchd-uninstall start stop restart status logs clear-logs help
.DEFAULT_GOAL := help

# 自分の環境の値（WORKDIR、ENV_FILE など）は local.mk に書く
-include local.mk

GOLANGCI_LINT := go tool -modfile=go.tool.mod golangci-lint
BIN ?= $(HOME)/bin
LABEL ?= local.slac
WORKDIR ?=
ENV_FILE ?= $(CURDIR)/.env
LOG ?= $(HOME)/Library/Logs/slac.log
PLIST ?= $(HOME)/Library/LaunchAgents/$(LABEL).plist
DOMAIN := gui/$(shell id -u)

##@ Build

install: ## Install slac to GOBIN
	go install .

build: ## Build slac to $(BIN)/slac (default ~/bin; launchd runs this one)
	mkdir -p $(BIN)
	go build -o $(BIN)/slac .

##@ Development

check: generate ## Check code formatting, run tests, and lint
	$(MAKE) fmt lint test

generate: ## Regenerate the test mocks with moq (after changing an interface)
	go generate ./...

fmt: ## Check code formatting with gofmt
	@files="$$(gofmt -l .)"; if [ -n "$$files" ]; then echo "$$files"; exit 1; fi

lint: ## Lint with golangci-lint
	$(GOLANGCI_LINT) run -v

lint-fix: ## Lint with golangci-lint and fix
	$(GOLANGCI_LINT) run -v --fix

test: ## Test and write the coverage to coverage.out
	go test -race -coverprofile=coverage.out -covermode=atomic ./...

cover: test ## Test and show the coverage per function
	go tool cover -func=coverage.out

##@ Run in the background (launchd)

launchd-install: build ## Put the launchd script and plist in place (needs WORKDIR; see local.mk)
	@test -n "$(WORKDIR)" || { echo "WORKDIR is empty. Set it in local.mk or run: make launchd-install WORKDIR=/path/to/repos"; exit 1; }
	@test -f "$(ENV_FILE)" || { echo "ENV_FILE not found: $(ENV_FILE)"; exit 1; }
	sed -e 's|__ENV_FILE__|$(ENV_FILE)|g' -e 's|__BIN__|$(BIN)|g' -e 's|__WORKDIR__|$(WORKDIR)|g' \
		docs/launchd/slac-launchd.tmpl > $(BIN)/slac-launchd
	chmod +x $(BIN)/slac-launchd
	mkdir -p $(dir $(PLIST)) $(dir $(LOG))
	sed -e 's|__LABEL__|$(LABEL)|g' -e 's|__BIN__|$(BIN)|g' -e 's|__LOG__|$(LOG)|g' \
		docs/launchd/slac.plist.tmpl > $(PLIST)
	plutil -lint $(PLIST)

launchd-uninstall: ## Stop slac and remove what launchd-install put in place (local.mk and ENV_FILE stay)
	if launchctl print $(DOMAIN)/$(LABEL) >/dev/null 2>&1; then launchctl bootout $(DOMAIN)/$(LABEL); fi
	rm -f $(PLIST) $(BIN)/slac-launchd $(BIN)/slac $(LOG)

start: ## Register slac with launchd and start it
	launchctl bootstrap $(DOMAIN) $(PLIST)

stop: ## Stop slac and unregister it from launchd (the plist stays)
	launchctl bootout $(DOMAIN)/$(LABEL)

restart: build ## Rebuild slac and restart it under launchd
	launchctl kickstart -k $(DOMAIN)/$(LABEL)

status: ## Show whether slac is running under launchd
	@launchctl print $(DOMAIN)/$(LABEL) | grep -E 'state|pid|last exit'

logs: ## Follow the slac log (Ctrl+C to quit)
	tail -f $(LOG)

clear-logs: ## Empty the slac log
	: > $(LOG)

##@ Help

help: ## Display this help
	@awk 'BEGIN {FS = ":.*## "; printf "Usage:\n  make \033[36m<target>\033[0m\n"} \
		/^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2} \
		/^##@/ {printf "\n\033[1m%s\033[0m\n", substr($$0, 5)}' $(MAKEFILE_LIST)
