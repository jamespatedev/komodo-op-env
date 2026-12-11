# komodo-op-env

Pull a [Komodo](https://komo.do) stack's secrets from [1Password](https://1password.com) on every deploy.

Status: built and tested against a fake `op` CLI. Not yet run against a real 1Password account or a Komodo
deploy. CI publishes the image from `main` and version tags.

1Password holds the only copy of each secret. Each deploy fetches the stack's current values, so a rotated
secret reaches the containers on the next redeploy.

## How it works

A small container image (based on `1password/op`) that a stack's `pre_deploy` hook runs on the Periphery host
just before `docker compose up`. Komodo runs `pre_deploy` in the stack's run directory, where the compose files are.

1. **It finds the variables the stack uses** by scanning its compose files for `${VAR}`, `${VAR:-default}`
   (and the other compose forms) and `$VAR`. `$$` is a literal dollar, and YAML comments don't count.
2. **It looks each one up in 1Password:** a field labelled `VAR` in the item named after the stack, then
   in an item named `shared`, all in one vault. Each item is fetched once (`op item get --format json`).
3. **It writes `.env.<stack>`** (mode 600, atomically) next to the compose file. The stack loads it with
   `additional_env_files`, so compose interpolation sees the values. Values are quoted so compose reads them
   back exactly, including quotes, `$`, backslashes and newlines.
4. **Secret files:** a compose top-level `secrets:` entry with `file: ./secrets/<stack>/<NAME>` gets that file,
   holding field `NAME`, for images that read `*_FILE` variables. The directory is mode 700; the file is 644
   because compose bind-mounts it as is and the container's user often isn't its owner. An
   `environment: VAR` secret puts `VAR` in `.env.<stack>`.

Variables set in the stack's own env file (Komodo's Environment, written to `.env`) aren't fetched: Komodo
passes that file last, so it wins anyway.

A variable that isn't found is an error, naming the variable, the items searched and the vault, unless it's set
in the stack's own env file or used only with a compose default (`${VAR:-x}`, `${VAR-x}`, `${VAR:+x}`).
Nothing is written then. The tool never prints a value.

If 1Password can't be reached (network, timeout, server error), it keeps the previous `.env.<stack>` and secret
files and warns, as long as they still hold every required variable. A missing variable, an unknown vault or a
rejected token still fails.

### Setup

1. A 1Password vault for the stacks, and a service account with read access to that vault only.
2. A Komodo **secret** variable `OP_SERVICE_ACCOUNT_TOKEN` holding the service account's token.
3. A Komodo **non-secret** variable `OP_ENV` holding the run command, so stacks don't repeat it:
   ```
   docker run --rm --user "$(stat -c %u:%g .)" -v "$PWD:/work" -e OP_SERVICE_ACCOUNT_TOKEN=[[OP_SERVICE_ACCOUNT_TOKEN]] -e OP_VAULT=Homelab ghcr.io/jamespatedev/komodo-op-env@sha256:...
   ```
   Komodo fills in non-secret variables first and secret ones second, so the token inside `OP_ENV` gets filled
   in, and the deploy log shows it as `<OP_SERVICE_ACCOUNT_TOKEN>`. `--user` makes the written files belong to
   the run directory's owner. `$PWD` must be the same path on the host as in Periphery, as in Komodo's
   standard Periphery setup (root directory mounted at the same path).
4. In each stack:
   ```toml
   [stack.config]
   pre_deploy = { command = "[[OP_ENV]] mystack" }
   additional_env_files = [{ path = ".env.mystack", track = false }]
   ```
   `track = false` matters: Komodo checks tracked env files exist before `pre_deploy` runs, and reads their
   contents into Core. If the stack sets `file_paths`, pass the same files:
   `[[OP_ENV]] mystack -f compose.yaml -f compose.prod.yaml`.
5. In a repo-based stack, add `.env.*` and `secrets/` to the repo's `.gitignore`.

The image is multi-arch (amd64, arm64). Pin it by the digest CI prints in the run summary.

### Several stacks

Every stack runs its own short-lived container from the same image. Each one reads its own stack's compose files
and items and writes its own `.env.<stack>`, so stacks can deploy at once and come from different repos.

### Commands

- `komodo-op-env <stack>`: fetch and write, as above.
- `komodo-op-env check <stack>`: list each variable, what it's used for, and where it would come from (item,
  stack env file, compose default, or `MISSING`), without values. Exits 1 if any is missing.
- `komodo-op-env migrate <stack> <env-file>`: copy an existing env file's variables into item `<stack>`
  (created as a Secure Note if needed), using a temporary token with write access. Prints names only, and
  passes values to `op` on stdin. A field that already holds a different value is kept unless `--overwrite`;
  `--used` copies only the variables the compose files use; `--dry-run` writes nothing. Use `shared` as the
  stack name to fill the shared item.
- `komodo-op-env version`

Flags go anywhere on the command line:

| Flag | Default | |
|---|---|---|
| `-f`, `--file` | `compose.yaml` | Compose file, relative to `--dir`. Repeat for several, like Komodo's `file_paths`. |
| `--env-file` | `.env`, if present | The stack's own env file; its variables aren't fetched. Repeatable. |
| `--dir` | working directory | The stack's run directory. |
| `--vault` | `$OP_VAULT` | 1Password vault. |
| `--out` | `.env.<stack>` | Env file to write, relative to `--dir`. |
| `--timeout` | `60s` | Limit for each `op` call. |

Exit codes: 0 done (including keeping the last good file), 1 error, 2 bad usage.

Running `migrate` or `check` by hand from the stack's run directory:

```
read -rs OP_SERVICE_ACCOUNT_TOKEN && export OP_SERVICE_ACCOUNT_TOKEN
docker run --rm --user "$(stat -c %u:%g .)" -v "$PWD:/work" -e OP_SERVICE_ACCOUNT_TOKEN -e OP_VAULT=Homelab \
  ghcr.io/jamespatedev/komodo-op-env@sha256:... migrate mystack .env.old --used
```

## Development

`go test ./...` runs everything against a fake `op` (the test binary itself, put on `PATH` as `op`); no
1Password account is needed. `FuzzQuoteRoundTrip` checks the env file quoting against compose's own parser.

## Later

- Komodo Actions for `check`, rotate-and-redeploy-users, and `migrate`.
- A template stack and a Resource Sync snippet.

## License

Apache 2.0
