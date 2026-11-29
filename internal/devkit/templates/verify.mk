
# --- verify --------------------------------------------------------------------
#
# `make verify` answers "is this change shippable": exit 0 means yes. It never
# prompts, and writes .verify/summary.md (one row per step) with each step's log
# beside it, on a failing run too. Gitignore .verify/.
#
# Add the format check, lint and typecheck this stack has as more steps. Read
# DATABASE_URL and PORT from the environment rather than fixing them here, so
# two runs on one machine do not collide.

VERIFY_DIR ?= .verify
VERIFY_SUMMARY := $(VERIFY_DIR)/summary.md

.PHONY: verify verify-full

# $(call verify_step,name,command): run command with its output in
# .verify/<name>.log, add a summary row, and stop on failure.
define verify_step
	@start=$$(date +%s); \
	if ( $(2) ) >$(VERIFY_DIR)/$(1).log 2>&1 </dev/null; then res=pass; else res=fail; fi; \
	printf '| %s | %s | %ss |\n' '$(1)' "$$res" "$$(( $$(date +%s) - start ))" >>$(VERIFY_SUMMARY); \
	echo "$$res  $(1)"; \
	if [ "$$res" = fail ]; then \
		tail -n 60 $(VERIFY_DIR)/$(1).log; \
		echo "verify: step '$(1)' failed; log in $(VERIFY_DIR)/$(1).log, summary in $(VERIFY_SUMMARY)"; \
		exit 1; \
	fi
endef

define verify_reset
	@rm -rf $(VERIFY_DIR) && mkdir -p $(VERIFY_DIR)
	@printf '| step | result | time |\n| --- | --- | --- |\n' >$(VERIFY_SUMMARY)
endef

define verify_fast
	$(call verify_step,test,$(MAKE) --no-print-directory test)
	$(call verify_step,smoke,$(MAKE) --no-print-directory up && $(MAKE) --no-print-directory status; rc=$$?; $(MAKE) --no-print-directory down; exit $$rc)
endef

## verify: tests, then start the project and smoke it once; writes .verify/summary.md
verify:
	$(verify_reset)
	$(verify_fast)
	@echo "verify passed; summary in $(VERIFY_SUMMARY)"

## verify-full: verify plus the slow suites and e2e (what CI runs)
verify-full:
	$(verify_reset)
	$(verify_fast)
	@# Add the slow suites and e2e here as more verify_step calls.
	@echo "verify-full passed; summary in $(VERIFY_SUMMARY)"
