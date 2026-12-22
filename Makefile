VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/ijcodelabs/vigil/internal/version.Version=$(VERSION)

# vigil-agent, vigil-server and vigil-relay each carry only their part.
# vigil holds the operator tools and, for one release, all three as well.
BINS := vigil vigil-agent vigil-server vigil-relay vigil-module-gpu

.PHONY: build linux test size
build:
	for b in $(BINS); do go build -ldflags "$(LDFLAGS)" -o bin/$$b ./cmd/$$b || exit 1; done

# Static binaries: copy one file to any Debian/RHEL/Ubuntu host.
linux:
	for arch in amd64 arm64; do for b in $(BINS); do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$$b-linux-$$arch ./cmd/$$b || exit 1; \
	done; done

test:
	go test ./...

# Size budgets in bytes for the static linux/amd64 binaries that run on
# every host. On 2026-10-25 the agent was 15.6 MB (21.0 before gRPC went)
# and the relay 7.7 MB; raise a budget only knowingly, never just to make
# the check pass.
AGENT_MAX ?= 17000000
RELAY_MAX ?= 9000000
size: linux
	@check() { s=$$(wc -c < bin/$$1-linux-amd64 | tr -d ' '); echo "$$1: $$s bytes (budget $$2)"; [ $$s -le $$2 ] || { echo "$$1 is over its size budget"; exit 1; }; }; \
	check vigil-agent $(AGENT_MAX) && check vigil-relay $(RELAY_MAX)

# Release archives in dist/, as the release workflow makes them for a tag:
# one per binary and architecture with the licence, the README and the
# unit file, plus SHA256SUMS. `vigil` is also built for macOS, where the
# operator tools (`vigil apply`) are often run.
#   make release VERSION=v0.2.0
SHA256 := $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo shasum -a 256)
.PHONY: release release-notes
release: linux
	rm -rf dist && mkdir -p dist
	for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=darwin GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o bin/vigil-darwin-$$arch ./cmd/vigil || exit 1; \
	done
	for t in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do for b in $(BINS); do \
		[ -f bin/$$b-$$t ] || continue; \
		d=$$b-$(VERSION:v%=%)-$$t; mkdir -p dist/$$d; \
		cp bin/$$b-$$t dist/$$d/$$b && cp LICENSE README.md dist/$$d/ || exit 1; \
		[ ! -f deploy/$$b.service ] || cp deploy/$$b.service dist/$$d/; \
		tar -C dist -czf dist/$$d.tar.gz $$d && rm -r dist/$$d || exit 1; \
	done; done
	cd dist && $(SHA256) *.tar.gz > SHA256SUMS
	@ls -l dist

# The CHANGELOG.md section for VERSION: the text of its GitHub release.
release-notes:
	@scripts/release-notes.sh $(VERSION)

# Recompile the eBPF probe. Needs a container runtime; set CONTAINER=docker
# if you do not use podman.
CONTAINER ?= podman
.PHONY: bpf
bpf:
	$(CONTAINER) run --rm -v $(CURDIR):/src -w /src docker.io/library/golang:1.27.5@sha256:136941523eae697a27517a6ecc060bdb3638096779dc6159a0760eb4f784a0cd sh -c \
		'apt-get update -qq && apt-get install -y -qq clang llvm libbpf-dev >/dev/null && go generate ./internal/events/'
