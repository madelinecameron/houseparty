COMPOSE ?= docker compose
LOG_LINES ?= 200
DEV_PORT ?= $(or $(PORT),{{PORT}})
DEV_HEALTH ?= http://localhost:$(DEV_PORT){{HEALTH_PATH}}

.PHONY: up down logs status url help

## up: start everything and wait until it is actually serving
up:
	$(COMPOSE) up -d --wait

## down: stop everything, keeping the data
down:
	$(COMPOSE) down

## logs: recent output, bounded and non-following
logs:
	$(COMPOSE) logs --tail $(LOG_LINES) --no-color

## status: is everything up (exit code is the answer)
status:
	@$(COMPOSE) ps
	@test -n "$$($(COMPOSE) ps --status running -q)" || { echo "nothing running"; exit 1; }

## url: where the project is listening, one per line
url:
	@echo "http://localhost:$(DEV_PORT)"
	@echo "$(DEV_HEALTH)"

{{TEST_TARGET}}## help: list targets
help:
	@grep -hE '^## ' $(MAKEFILE_LIST) | sed 's/^## //' | awk -F': ' '{printf "  \033[1m%-8s\033[0m %s\n", $$1, $$2}'
