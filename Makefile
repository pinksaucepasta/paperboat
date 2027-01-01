.PHONY: build test hooks dev start dev-info dev-logs dev-code dev-reset

# Linux host binaries in ignored .build/.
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
	cd edge && go test -exec "$(CURDIR)/tools/ci/pg-test-exec.sh" ./...
	cd server && go test -exec "$(CURDIR)/tools/ci/pg-test-exec.sh" ./...

# Everything Paperboat needs on this computer, rebuilt as it changes (README.md, Developing): server/cmd/paperboat-dev.
DEV = mkdir -p .dev/bin && cd server && CGO_ENABLED=0 go build -trimpath -buildvcs=false -o ../.dev/bin/paperboat-dev ./cmd/paperboat-dev && cd .. && exec "$(CURDIR)/.dev/bin/paperboat-dev"
dev:
	@$(DEV) up

# The same without development mode: console and admin panel are built, nothing is watched. Again: rebuilds what changed and restarts.
start:
	@$(DEV) start

# Addresses, accounts and how to join a computer, as of the last start.
dev-info:
	@$(DEV) info

# What the parts write, as it comes; PART=server (console, admin, node, services, database) shows one.
dev-logs:
	@test -f .dev/dev.log || { echo "There is no log yet: run make dev or make start first."; exit 1; }
	@tail -n 100 -F .dev/dev.log | grep --line-buffered '^$(PART)'

# The admin's authenticator code now.
dev-code:
	@$(DEV) code

# Delete the development data and start over with the next make dev or make start.
dev-reset:
	@$(DEV) reset

# Git hooks of this clone: formatting before a commit, formatting and source policy before a push.
hooks:
	git config core.hooksPath tools/hooks
