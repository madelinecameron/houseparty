
VERIFY_DIR ?= .verify
VERIFY_SUMMARY := $(VERIFY_DIR)/summary.md

.PHONY: verify verify-full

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

## verify: run checks and write .verify/summary.md
verify:
	@mkdir -p "$(VERIFY_DIR)"
	@printf '| step | result | time |\n| --- | --- | --- |\n' >"$(VERIFY_SUMMARY)"
{{VERIFY_TEST}}	$(call verify_step,smoke,$(MAKE) --no-print-directory up && $(MAKE) --no-print-directory status; rc=$$?; $(MAKE) --no-print-directory down; exit $$rc)
	@echo "verify passed. Summary in $(VERIFY_SUMMARY)"

## verify-full: run the full verification suite
verify-full: verify
