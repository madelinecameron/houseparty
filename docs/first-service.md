# Add your first service

By the end of this guide you can preview how Houseparty would reach an
existing staging server and update one Compose service. You can complete
the whole exercise with a fictional hostname and no credentials.

## 1. Install the CLI

After the [example walkthrough](../README.md#try-it-with-fictional-services),
run `make install` from the Houseparty checkout. It installs into
`~/.local/bin` by default. Put that directory on your `PATH`.

You can also install directly with Go 1.26.12 or newer.

```sh
go install github.com/madelinecameron/houseparty/cmd/houseparty@main
```

Ensure your Go binary directory is on `PATH`. Check which binary you are
running with `command -v houseparty` and `houseparty --version`.

## 2. Describe an existing server

Run the following in a POSIX shell. Keep the same terminal open for the
rest of the guide. It creates a new temporary directory, leaving your
usual registry and configuration alone.

```sh
registry=$(mktemp -d)
mkdir -p "$registry/acme"
cat > "$registry/acme/staging.yaml" <<'YAML'
project: acme
env: staging
services:
  - name: web
    role: app
    connect: ssh
    user: deploy
    host: web.example.com
    deploy:
      method: compose
      path: /srv/acme
      service: app
YAML
```

Read `acme/staging/web` as **project / environment / service**. The
`host` and `user` select the SSH destination. The `deploy` block says
that the Compose project lives at `/srv/acme` on that server and calls
its application container `app`. Omit the entire `deploy` block if you
only want to look up and connect to the service.

## 3. Check the plan

```sh
houseparty --registry "$registry" validate
houseparty --registry "$registry" find acme staging
houseparty --registry "$registry" join acme staging web --dry-run
houseparty --registry "$registry" deploy acme staging web --dry-run
```

Check all four results before changing the example.

| Command | What you should see |
| --- | --- |
| `validate` | One valid manifest |
| `find` | A row for `web` on `web.example.com` |
| `join` | `ssh deploy@web.example.com` |
| `deploy` | A remote command that enters `/srv/acme`, checks the Compose configuration, pulls `app` and starts it |

Change `host` to `staging.example.com` and repeat the two previews.
Both targets change. The service name on your command line stays the same.

**A preview checks the plan.** It cannot tell you whether the host is
reachable, the SSH key works or the image is available.

## 4. Adopt it for staging

Copy the manifest into a private registry at `acme/staging.yaml`. Set
the real host, user, path and Compose service name. Check that the deploy
account can use Docker Compose and the server has the Compose file,
configuration, image access and `flock` needed for the deployment.

Point `HOUSEPARTY_REGISTRY` at the root of your private checkout, or keep
passing `--registry`. Run `houseparty config` to check the selected path.
Validate and preview again against that exact checkout. Review the manifest
as code before sharing it.

**The next step changes the server.** Once you have verified the real
staging target, `houseparty deploy acme staging web` performs the deploy.
Use `--all` in place of `web` only when you intend to deploy the whole environment.
Check the application and inspect `houseparty history acme staging web --local`.
To automate health checks, [configure a watch](deployments.md#watch-a-deployment).

## If something looks wrong

| Symptom | What to check |
| --- | --- |
| `houseparty` cannot be found | Use `bin/houseparty` from the checkout or add the installation directory to `PATH`. |
| You see a different project | Check the registry root. Pass the directory containing `acme/`, one level above the project. |
| The plan targets the whole Compose stack | Set `deploy.service` to the service key in the remote Compose file. |
| The preview works but the connection fails | Check the SSH account, network reachability and host key using your normal SSH tools. |

[Registry fields](registry.md) · [Deploy methods](deployments.md) · [Security](../SECURITY.md)
