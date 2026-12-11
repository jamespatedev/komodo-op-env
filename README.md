# komodo-op-env

Pull a [Komodo](https://komo.do) stack's secrets from [1Password](https://1password.com) on every deploy.

Status: design. Nothing to install yet.

## Why

Komodo stacks usually get secrets from a `.env` file on the host, or from Komodo variables marked secret. Both
keep a plaintext copy you maintain by hand, and rotating a password means editing it in two places. Since Komodo
2.3.0, a successful deploy also stores the resolved compose config, `env_file` values included, unredacted in its
Update log ([komodo#1636](https://github.com/moghtech/komodo/issues/1636)).

komodo-op-env keeps 1Password as the only copy. Each deploy fetches the stack's current values, so a rotated
secret reaches the containers on the next redeploy, and nothing secret is stored in Komodo itself.

## How it works

It isn't a Komodo plugin: Komodo has no plugin system. It's a small container image (based on `1password/op`)
that a stack's `pre_deploy` hook runs on the Periphery host just before `docker compose up`.

1. **The stack names its secrets by using them.** The tool scans the stack's compose files for `${VAR}`
   references. There's no template and no list to keep in sync.
2. **It looks each one up in 1Password by convention:** a field named `VAR` in the item named after the stack, then
   in an item named `shared`, all in one vault.
3. **It writes `.env.<stack>`** (mode 600) next to the compose file. The stack loads it with
   `additional_env_files`, so compose interpolation sees the values.
4. **Secret files:** a reference under a compose top-level `secrets:` entry (`file: ./secrets/<stack>/<NAME>`)
   gets a file instead of an env var, for images that read `*_FILE` variables. Those values never enter the
   environment or the compose config Komodo logs.

A variable that isn't found is an error, naming the variable and the items searched, unless it's set in the
stack's own environment or has a compose default (`${VAR:-x}`). The tool never prints a value.

If 1Password can't be reached, it keeps the last good file and warns, so an outage doesn't stop a redeploy of an
unchanged stack. A missing variable still fails.

### Setup

1. A 1Password vault for the stacks, and a service account with read access to that vault only.
2. A Komodo secret variable `OP_SERVICE_ACCOUNT_TOKEN` holding the service account's token.
3. A Komodo variable `OP_ENV` holding the run command, so stacks don't repeat it:
   ```
   docker run --rm -e OP_SERVICE_ACCOUNT_TOKEN=[[OP_SERVICE_ACCOUNT_TOKEN]] -e OP_VAULT=Homelab -v "$PWD:/work" ghcr.io/jamespatedev/komodo-op-env@sha256:...
   ```
4. In each stack:
   ```toml
   [stack.config]
   pre_deploy = { command = "[[OP_ENV]] mystack" }
   additional_env_files = [{ path = ".env.mystack", track = false }]
   ```

### Several stacks

Every stack runs its own short-lived container from the same image. Each one reads only its own stack's
compose files and items and writes only its own `.env.<stack>`, so stacks deploying at once don't interfere and
can come from different repos. The image is pinned by digest.

### Commands

- `komodo-op-env <stack>`: fetch and write, as above.
- `komodo-op-env check <stack>`: list which variables would resolve and from which item, without values.
- `komodo-op-env migrate <stack> <env-file>`: copy an existing `.env` into 1Password items, using a temporary
  token with write access. Prints names only.

## Alternatives considered

- **Writing into Komodo's own secret variables** (as komodo-op does):
  this keeps a second copy, which runs into komodo#1636, and needs a sync schedule instead of fetching at deploy time.
- **Cicada / OpenBao / Vault:** a secret server to run and back up, and no 1Password backend.
- **dotenvx:** encrypted `.env` files committed to the repo. A poor fit for a public infra repo, and the key still has
  to live somewhere.
- **`op run` / `op inject` by hand:** the core of this tool. komodo-op-env adds the lookup convention, the Komodo
  wiring and the failure handling.

## Later

- Komodo Actions for `check`, rotate-and-redeploy-users, and `migrate`.
- A template stack and a Resource Sync snippet.

## License

Apache 2.0
