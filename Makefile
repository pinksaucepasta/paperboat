.PHONY: build test hooks dev start dev-info dev-logs dev-code dev-reset

MODULES = shared cli relay edge helper server

# The programs for this computer, in .build/. A release's own server address and version are not in them:
# `pb login --server <address>` names the server.
build:
	@mkdir -p .build
	cd cli && CGO_ENABLED=0 go build -trimpath -o ../.build/ ./cmd/pb
	cd relay && CGO_ENABLED=0 go build -trimpath -o ../.build/ ./cmd/paperboat-relay
	cd edge && CGO_ENABLED=0 go build -trimpath -o ../.build/ ./cmd/paperboat-edge
	cd helper && CGO_ENABLED=0 go build -trimpath -o ../.build/ ./cmd/pbh
	cd server && CGO_ENABLED=0 go build -trimpath -o ../.build/ ./cmd/paperboat-server

# vet and unit tests of every Go module. Tests that need PostgreSQL are skipped without PAPERBOAT_TEST_DATABASE_DSN (tools/ci/pg-test-exec.sh).
test:
	@for module in $(MODULES); do \
	  echo "== $$module"; \
	  (cd $$module && go vet ./... && go test -exec "$(CURDIR)/tools/ci/pg-test-exec.sh" ./...) || exit 1; \
	done

# The whole of Paperboat on this computer (CONTRIBUTING.md, "Run all of it"): server/cmd/paperboat-dev.
DEV = mkdir -p .dev/bin && cd server && CGO_ENABLED=0 go build -trimpath -buildvcs=false -o ../.dev/bin/paperboat-dev ./cmd/paperboat-dev && cd .. && exec "$(CURDIR)/.dev/bin/paperboat-dev"

# Rebuilt as the code changes.
dev:
	@$(DEV) up

# As a release has it: console and admin panel are built, nothing is watched. Run again to rebuild what changed.
start:
	@$(DEV) start

# Addresses, accounts and how to join a computer.
dev-info:
	@$(DEV) info

# What the parts write; PART=server shows one (console, admin, node, services, database).
dev-logs:
	@test -f .dev/dev.log || { echo "There is no log yet: run make dev or make start first."; exit 1; }
	@tail -n 100 -F .dev/dev.log | grep --line-buffered '^$(PART)'

# The admin's authenticator code now.
dev-code:
	@$(DEV) code

# Delete the development data.
dev-reset:
	@$(DEV) reset

# Git hooks for this clone: formatting before a commit, formatting and source policy before a push.
hooks:
	git config core.hooksPath tools/hooks
