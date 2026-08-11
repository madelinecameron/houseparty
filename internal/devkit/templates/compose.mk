# The development contract, over Docker Compose.
#
# Copy this into a repository as `dev.mk` and `include dev.mk` from the
# Makefile, or paste the targets in directly. Either way the point is that
# `make up` means the same thing here as everywhere else.
#
# Run `houseparty dev contract` for what each verb has to guarantee, and
# `houseparty dev check` to find out whether this repository actually does.

COMPOSE ?= docker compose
LOG_LINES ?= 200

.PHONY: up down logs status url test help

## up: start everything and wait until it is actually serving
up:
	@# --wait is the load-bearing flag. Without it compose returns as soon as
	@# containers are created, an agent probes immediately, gets connection
	@# refused, and concludes the project is broken.
	$(COMPOSE) up -d --wait

## down: stop everything, keeping the data
down:
	@# No -v. Wiping the database is `make nuke`, so that tidying up can never
	@# destroy state by accident.
	$(COMPOSE) down

## nuke: stop everything AND delete the data
nuke:
	$(COMPOSE) down -v

## logs: recent output, bounded and non-following
logs:
	$(COMPOSE) logs --tail $(LOG_LINES) --no-color

## status: is everything up (exit code is the answer)
status:
	@$(COMPOSE) ps
	@# `ps` alone exits zero even when nothing runs, so ask a real question.
	@test -n "$$($(COMPOSE) ps --status running -q)" || { echo "nothing running"; exit 1; }

## url: where the project is listening, one per line
url:
	@echo http://localhost:{{PORT}}
	@echo http://localhost:{{PORT}}{{HEALTH_PATH}}

## test: the project's own suite
test:
	{{TEST_COMMAND}}

## help: list targets
help:
	@grep -hE '^## ' $(MAKEFILE_LIST) | sed 's/^## //' | awk -F': ' '{printf "  \033[1m%-8s\033[0m %s\n", $$1, $$2}'
