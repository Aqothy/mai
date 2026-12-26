.DEFAULT_GOAL := build
SHELL := /bin/bash

CLIENT_GEN_STAMP := tools/client-gen/node_modules/.package-lock.json

# File search links FFF's C library (internal/workspacesearch/fff): the
# aarch64-apple-darwin dylib from the pinned release, checked against the
# SHA-256 the release publishes beside it, and fff.h from the same tag, which
# GitHub serves without a checksum, so its SHA-256 is pinned here. The dylib's
# install name is upstream's CI path, so it is renamed to @rpath and re-signed.
# The daemon loads it at run time from $(FFF_DIR)/lib (the binary's rpath).
# The tag is the version in finder_darwin.go's cgo paths. To move the pin,
# take a release tag (never a nightly), change it there and both checksums
# below, and check that the functions finder_darwin.go calls kept their
# signatures.
FFF_TAG := $(shell sed -n 's|^\#cgo CFLAGS: .*/build/fff/\([^/]*\)/include$$|\1|p' internal/workspacesearch/fff/finder_darwin.go)
FFF_DYLIB_SHA256 := 913b3a77d8586a6357584afebc2b5e1cfa53db5fc8f65ccc7332b0fda59ecd56
FFF_HEADER_SHA256 := 00caf0483ebc77461fbe0f79ab1c2b61f5b9fb5f1b39efc85d2b33bbb54a95de
FFF_DIR := build/fff/$(FFF_TAG)
FFF_STAMP := $(FFF_DIR)/.$(FFF_TAG)

.PHONY: client-gen-setup generate build run fff test fff-verify check verify verify-long lint test-short scopes test-rest race published acp-newest

client-gen-setup: $(CLIENT_GEN_STAMP)

$(CLIENT_GEN_STAMP): tools/client-gen/package.json tools/client-gen/package-lock.json
	npm --prefix tools/client-gen ci --ignore-scripts

generate: client-gen-setup fff
	go generate ./api/wire

build: fff
	go build ./...

run: fff
	go run ./cmd/maiD

test: fff
	go test ./...

fff: $(FFF_STAMP)

$(FFF_STAMP):
	@test -n "$(FFF_TAG)" || { echo "no FFF version in finder_darwin.go's cgo paths" >&2; exit 1; }
	rm -rf build/fff
	mkdir -p $(FFF_DIR)/include $(FFF_DIR)/lib
	curl -fsSL -o $(FFF_DIR)/lib/libfff_c.dylib \
		https://github.com/dmtrKovalenko/fff/releases/download/$(FFF_TAG)/c-lib-aarch64-apple-darwin.dylib
	curl -fsSL -o $(FFF_DIR)/include/fff.h \
		https://raw.githubusercontent.com/dmtrKovalenko/fff/$(FFF_TAG)/crates/fff-c/include/fff.h
	echo '$(FFF_DYLIB_SHA256)  $(FFF_DIR)/lib/libfff_c.dylib' | shasum -a 256 -c
	echo '$(FFF_HEADER_SHA256)  $(FFF_DIR)/include/fff.h' | shasum -a 256 -c
	install_name_tool -id @rpath/libfff_c.dylib $(FFF_DIR)/lib/libfff_c.dylib
	codesign --force --sign - $(FFF_DIR)/lib/libfff_c.dylib
	@touch $(FFF_STAMP)

# Proves the FFF dylib loads relocatably via @loader_path, the way a packaged
# daemon would load it.
fff-verify: fff
	sh tools/fff-smoke/verify_staged.sh $(FFF_DIR)/lib

# The checks. `check` is for every edit, `verify` for a finished change, `verify-long` for a
# milestone. Each result is kept until a file it read changes: Go
# keeps its tests', and build/checked the rest. Two run at once: GOMAXPROCS bounds the cores each
# uses, and nice leaves those to whatever else the machine does.
export GOMAXPROCS ?= $(shell echo $$(( ($$(getconf _NPROCESSORS_ONLN) + 1) / 2 )))

CHECKED := build/checked

check: fff
	@$(MAKE) --no-print-directory -j2 lint test-short

# The scopes take as long as all the rest.
verify: fff
	@$(MAKE) --no-print-directory -j2 scopes lint test-rest race $(CHECKED)/mutate

# Names the packages whose tests took over $(1) seconds. It fails nothing: a busy machine is slow too.
slow = awk '{ print } $$1 == "ok" && $$3 + 0 > $(1) { print "SLOW: " $$2 " took " $$3 ", over $(1)s" }'

lint: fff
	nice golangci-lint run ./...

test-short: fff
	@set -o pipefail; nice go test -short ./... | $(call slow,15)

scopes: fff
	nice go test ./internal/core/kernel/check -run '^TestScopes$$'

test-rest: fff published
	@set -o pipefail; nice go test ./... -skip '^TestScopes$$' | $(call slow,30)

# What the providers publish, which the adapters' feature lists are compared with. To move ACP's version, take a
# stable v1 release (schema-v1.*).
ACP_SCHEMA := 1.39.1

published:
	@tools/published.sh $(ACP_SCHEMA)

# ACP is no program that gets updated here, so a new release would go unnoticed.
acp-newest:
	@newest=$$(git ls-remote --tags --refs --sort=-v:refname https://github.com/agentclientprotocol/agent-client-protocol 'schema-v1.*' | sed 's|.*/schema-v||;q'); \
	test "$$newest" = "$(ACP_SCHEMA)" || { echo "ACP's schema $$newest is out: set ACP_SCHEMA to it" >&2; exit 1; }

race: fff
	nice go test -race ./internal/core/effects
	nice go test -race -short ./internal/adapter/adaptertest -run '^TestMadeUp$$'
	nice go test -race -short ./internal/adapters/claude

verify-long: verify acp-newest
	nice go test ./internal/core/kernel/check -run '^$$' -fuzz FuzzKernel -fuzztime 10m
	nice go test ./internal/adapters/claude -run '^$$' -fuzz '^FuzzLines$$' -fuzztime 3m
	nice go test ./internal/adapters/claude -run '^$$' -fuzz '^FuzzPieces$$' -fuzztime 1m
	go test ./internal/core/... ./internal/adapters/claude -run '^$$' -bench . -benchmem

# Every small change to the kernel must be noticed by a check. The tests of what it uses notice none.
$(CHECKED)/mutate: $(shell find internal/core/kernel -type f) $(shell find internal/core/model internal/core/effects internal/adapter -name '*.go' ! -name '*_test.go' ! -path '*/adaptertest/*')
	@mkdir -p $(@D)
	nice go run ./internal/core/kernel/mutate
	@touch $@
