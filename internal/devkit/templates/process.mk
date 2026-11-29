# The development contract, for a project that is not containerised.
#
# `up` has to do by hand what `docker compose up --wait` does for everyone else:
# start the dependency, start the process, and **poll until it actually answers**
# before returning. That poll is the whole contract — backgrounding a process
# without one is worse than having no `up` at all, because it reports success on
# a project that is not yet serving.
#
# Fill in the placeholders the scaffolder could not infer. `houseparty dev check`
# will tell you if you broke something.

LOG_LINES ?= 200
DEV_PORT ?= $(or $(PORT),{{PORT}})
DEV_HEALTH ?= http://localhost:$(DEV_PORT){{HEALTH_PATH}}
DEV_PIDFILE ?= .dev/app.pid
DEV_LOG ?= .dev/app.log

.PHONY: up down nuke logs status url test help

## up: start everything and wait until it actually answers
up:
	@mkdir -p .dev
	@# Start any local dependency here (a database, a queue) before the process.
	@if [ -f $(DEV_PIDFILE) ] && kill -0 $$(cat $(DEV_PIDFILE)) 2>/dev/null; then \
		echo "already running (pid $$(cat $(DEV_PIDFILE)))"; \
	else \
		{{RUN_COMMAND}} >>$(DEV_LOG) 2>&1 & echo $$! > $(DEV_PIDFILE); \
	fi
	@for i in $$(seq 1 60); do \
		curl -fsS $(DEV_HEALTH) >/dev/null 2>&1 && echo "up on :$(DEV_PORT)" && exit 0; \
		sleep 1; \
	done; \
	echo "did not answer on $(DEV_HEALTH) within 60s; see $(DEV_LOG)"; exit 1

## down: stop everything, keeping the data
down:
	@if [ -f $(DEV_PIDFILE) ]; then \
		pkill -P $$(cat $(DEV_PIDFILE)) 2>/dev/null || true; \
		kill $$(cat $(DEV_PIDFILE)) 2>/dev/null || true; \
		unlink $(DEV_PIDFILE) 2>/dev/null || true; \
	fi
	@echo "stopped"

## nuke: stop everything AND delete local state
nuke: down
	@echo "nothing persistent to delete yet — wire this up when there is"

## logs: recent output, bounded and not following
logs:
	@test -f $(DEV_LOG) && tail -n $(LOG_LINES) $(DEV_LOG) || echo "no log yet ($(DEV_LOG))"

## status: whether it answers; exit code is the answer
status:
	@curl -fsS $(DEV_HEALTH) >/dev/null 2>&1 \
		&& echo "up on :$(DEV_PORT)" \
		|| { echo "not answering on $(DEV_HEALTH)"; exit 1; }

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
