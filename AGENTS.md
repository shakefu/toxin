# toxin

Go port of pyconfig (Python) and jetconfig (Node.js): configuration
addressed by dot-notation keys, with optional etcd3 storage and in-process
sources. Spec-first — the yass spec set is the behavior contract. Porting
references live in the sibling repos `../pyconfig` and `../jetconfig`.

## Layout

- `root.yass.yaml` — project spec; read it first. Owns the `EnvNaming`
  design (every `TOXIN_*` environment variable).
- `10-etcd3.yass.yaml` — external etcd v3 behavior: keys and values,
  client, reads, writes, deletes, watches, error shapes.
- `20-api.yass.yaml` — public Go API: `Config`, Get/Set/Dump/Load/List/
  Clear/Watch, reload hooks, default instance, file cache.
- `30-cli.yass.yaml` — the `toxin` binary: Go source-scanner mode and
  etcd management subcommands.
- Root package (`*.go` at the repo root) — the public API of `20-api`:
  `Config`, construction and per-call options, the default instance.
  Every `TOXIN_*` read in `New` sits in one block gated by `WithEnv`.
- `configfile.go` — the JSON config-file source (`WithConfigFile`,
  `WithConfigFiles`, `TOXIN_CONFIG`); precedence is `root@Sources`.
  Files are read into a fresh map before the cache is touched, and
  `Config.fileOverrides` (under `Config.mu`) keeps watch events from
  displacing their values. The file cache saves only the backing
  settings `install` returns, never config-file-only keys.
  `Config.explicitKeys` records explicit `Set`s on file keys (`set.go`);
  a load's own write-through uses the unexported `set`, never `Set`.
  `Config.backing` tracks source values independently of file shadows so
  merging loads preserve the values the file cache can persist.
- `notify.go` — `Lookup` (cache-only read, background fetch on a miss)
  and `OnChange` (change callbacks on a dispatcher goroutine). Every
  cache write goes through `mutate`/`mutateLocked`, which diff the
  `Lookup`-visible values and keep the fetch bookkeeping; a new cache
  write path must too. `Config.defaultKeys` marks `Get` defaults, which
  `Lookup` hides. The watcher batches per response via `etcd.Event.Last`.
- `resync.go` — background retries (`retryTask`, stopped by `Close`) of a
  load whose etcd read failed, and the watch resynchronization run on
  `etcd.EventCreated` after a re-creation.
- `cmd/toxin` — the binary's `main`; version is set at link time.
- `internal/etcd` — the etcd v3 client layer behind `10-etcd3`. `New`
  reads `TOXIN_ETCD`/`TOXIN_AUTH`/`TOXIN_SSL_*`; `NewWithOptions` takes
  them pre-resolved without reading `TOXIN_*` or `ETCD_CLIENT_DEBUG`
  (process-level gRPC/Go settings like `HTTPS_PROXY` still apply).
- `internal/cli` — the scanner and the six management subcommands behind
  `30-cli`, on venom.
- `internal/log` — the levelled logger behind `TOXIN_LOGLEVEL`;
  `zap.go` adapts it to zap so the etcd client's diagnostics obey the
  same level.
- `internal/testutil` — the shared testcontainers etcd container the
  tests run against.
- `script/` — scripts-to-rule-them-all harness: thin stubs run drop-ins
  from `script/.<phase>/`; `script/test` runs the yass gates, the Go
  suite (real etcd via testcontainers) and gofmt/vet; `script/server`
  runs a local etcd.
- `.common-repo.yaml` — pins the common-repo upstreams (semantic-release,
  renovate, mise; scripts-to-rule-them-all and conventional-commits
  arrive transitively through them). Files those upstreams manage are
  upstream-owned: change them upstream, never in place.
- `mise.toml` + `mise.lock` — the dev toolchain: go (pinned in sync with
  `.go-version`, which goenv and setup-go read), prek, cocogitto, yass,
  and the docker trio (colima, docker-cli, docker-compose).
  `script/bootstrap` installs everything locked and fails fast when no
  docker daemon answers.

Numeric file prefixes are implementation order: etcd3 layer, then API,
then CLI.

## Required

- Specs must pass `yass validate` and `yass lint`; a change that breaks
  either is not done.
- New behavior lands in the spec set with, not after, the code that
  implements it.
- Commits follow Conventional Commits; merging a `feat:` or `fix:` to
  `main` releases via cocogitto (`release.yaml`).
- Managed files must match `common-repo apply`; a change that leaves
  `common-repo diff` nonzero is not done.

## Commands

```sh
script/test          # yass gates, go test (Docker: testcontainers starts
                     # a real etcd), gofmt and go vet
script/setup         # prek install; checks yass is on PATH
script/server        # local etcd on 127.0.0.1:2379
script/console -- -h # the toxin CLI against local etcd
common-repo diff     # managed files match what apply would write
yass list            # every document in the spec set
yass query root@toxin # one spec, references resolved
yass find PATTERN    # search obligation prose
```

## Maintaining this index

- Update the affected `AGENTS.md` files in the same change when paths,
  responsibilities, commands, dependencies, or conventions change.
- Keep indexes brief: record semantic entry points and non-obvious
  constraints; link to existing documentation instead of duplicating it.
- Add a directory index only when it provides useful navigation beyond its
  parent; omit generated, vendored, and fixture trees.
- Do not add `CLAUDE.md` files; Claude Code reads `AGENTS.md` natively, and a
  `CLAUDE.md` anywhere in the tree stops every `AGENTS.md` from loading.
