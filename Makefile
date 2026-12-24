.PHONY: build test smoke gate hooks

# Linux host binaries in ignored .build/. Cross-platform device builds: see AGENTS.md.
build:
	@mkdir -p .build
	cd cli && CGO_ENABLED=0 go build -trimpath -o ../.build/pb ./cmd/pb
	cd relay && CGO_ENABLED=0 go build -trimpath -o ../.build/paperboat-relay ./cmd/paperboat-relay
	cd edge && CGO_ENABLED=0 go build -trimpath -o ../.build/paperboat-edge ./cmd/paperboat-edge
	cd server && CGO_ENABLED=0 go build -trimpath -o ../.build/paperboat-server ./ee/cmd/paperboat-server

test:
	cd shared && go vet ./... && go test ./...
	cd cli && go vet ./... && go test ./...
	cd relay && go test ./...
	cd edge && go test -exec "$(CURDIR)/tools/pg-test-exec.sh" ./...
	cd server && go test -exec "$(CURDIR)/tools/pg-test-exec.sh" ./...

smoke:
	tools/device-smoke/smoke.sh --expect-version "$(VERSION)"

# Regression gate: run before every push (AGENTS.md).
gate:
	tools/gate.sh

# Pre-push hook: build, vet and lint the Go packages a push touches on a clean checkout of the pushed commit.
# One-time per clone (the setting is shared by every worktree of the clone).
hooks:
	git config core.hooksPath tools/hooks
	@echo "pre-push hook installed (tools/hooks/pre-push): local gofmt and rollback checks, build, vet, lint and generated files on a CircleCI job"
