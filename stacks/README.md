# Stack override directory

houseparty ships the **canonical** idealized-stack templates embedded in the
binary (see `internal/stack/builtin/`). This directory is the **override** dir:
drop a `<name>.yaml` here to replace or add to the builtins for this repo.

`houseparty init <project> <env> --stack <name>` resolves a stack by:

1. `./stacks/<name>.yaml` (this directory — wins if present)
2. the embedded builtin of the same name

To customize the default `standard-web` stack, copy the example and edit it:

```sh
cp stacks/standard-web.yaml.example stacks/standard-web.yaml
$EDITOR stacks/standard-web.yaml
```

The override dir is configurable via `stack_dir` in `~/.houseparty/config.yaml`.
