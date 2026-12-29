# Customize a server template

Use a stack when [provisioning a new server](../docs/provisioning.md).
For an existing host, start with [a service manifest](../docs/first-service.md).

`houseparty init` looks for a template named `<name>.yaml` in the
override directory and falls back to the [built-in templates](../internal/stack/builtin).
The default override directory is `./stacks` relative to the current
working directory. Set `stack_dir` in `~/.houseparty/config.yaml` to
use a different directory.

## Override the web stack

From the Houseparty checkout, copy the example and edit it. Check for
an existing override first.

```sh
cp -i stacks/standard-web.yaml.example stacks/standard-web.yaml
```

Review service names, image references, network exposure, backups and
the bootstrap script. Follow the [local rendering example](../docs/provisioning.md#inspect-the-default-stack)
from this directory's parent to inspect the generated files before
provisioning. Keep authentication keys out of templates and generated
files you share.
