# The development contract, for datastores in compose and the server on the host.
#
# This is the shape you want when hot reload through a bind mount is worse than
# hot reload on the host — which is most TypeScript and Python servers. `up`
# does both halves and returns only once the *server* answers: `compose --wait`
# covers the datastores, and nothing but the poll covers the server, which is
# the part anybody actually calls.
#
# Fill in the placeholders the scaffolder could not infer. `houseparty dev check`
# will tell you if you broke something.

COMPOSE ?= docker compose
LOG_LINES ?= 200

DEV_PORT ?= $(or $(PORT),{{PORT}})
DEV_HEALTH ?= http://localhost:$(DEV_PORT){{HEALTH_PATH}}
DEV_PIDFILE ?= .dev/server.pid
DEV_LOG ?= .dev/server.log

.PHONY: up down nuke logs status url test help

## up: start the datastores and the server, returning only once it answers
up:
	@mkdir -p .dev
	$(COMPOSE) up -d --wait
	@# Migrations go here, before the server starts.
	@if [ -f $(DEV_PIDFILE) ] && kill -0 $$(cat $(DEV_PIDFILE)) 2>/dev/null; then \
		echo "server already running (pid $$(cat $(DEV_PIDFILE)))"; \
	else \
		{{RUN_COMMAND}} >>$(DEV_LOG) 2>&1 & echo $$! > $(DEV_PIDFILE); \
	fi
	@for i in $$(seq 1 60); do \
		curl -fsS $(DEV_HEALTH) >/dev/null 2>&1 && echo "up on :$(DEV_PORT)" && exit 0; \
		sleep 1; \
	done; \
	echo "server did not answer on $(DEV_HEALTH) within 60s; see $(DEV_LOG)"; exit 1

## down: stop the server and the datastores, keeping the data
down:
	@if [ -f $(DEV_PIDFILE) ]; then \
		pkill -P $$(cat $(DEV_PIDFILE)) 2>/dev/null || true; \
		kill $$(cat $(DEV_PIDFILE)) 2>/dev/null || true; \
		unlink $(DEV_PIDFILE) 2>/dev/null || true; \
	fi
	$(COMPOSE) down

## nuke: stop everything AND delete the volumes
nuke: down
	$(COMPOSE) down -v

## logs: recent output from the server and the datastores, bounded
logs:
	@test -f $(DEV_LOG) && tail -n $(LOG_LINES) $(DEV_LOG) || echo "no server log yet ($(DEV_LOG))"
	@$(COMPOSE) logs --tail $(LOG_LINES) --no-color

## status: whether the server answers; exit code is the answer
status:
	@$(COMPOSE) ps
	@curl -fsS $(DEV_HEALTH) >/dev/null 2>&1 \
		&& echo "up on :$(DEV_PORT)" \
		|| { echo "server is not answering on $(DEV_HEALTH)"; exit 1; }

## url: where to reach it
url:
	@echo http://localhost:$(DEV_PORT)
	@echo $(DEV_HEALTH)

## test: the test suite
test:
	{{TEST_COMMAND}}

## help: list targets
help:
	@grep -hE '^## ' $(MAKEFILE_LIST) | sed 's/^## //' | awk -F': ' '{printf "  \033[1m%-8s\033[0m %s\n", $$1, $$2}'
