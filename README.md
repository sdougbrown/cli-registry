# cli-registry

Turn pre-registered CLI commands into typed tool calls.

A **registered CLI** is a small manifest describing a real command-line
interface—argv, flags, and an input JSON Schema. `cli-registry` compiles it into
a standard tool, validates arguments against the schema before spawning,
executes the command through a bounded process engine, and decodes the result.
A tool is a data file, not a rebuild.

## Why

Adding features to a harness normally requires one of two approaches:

- **Skill file** — prose the model reads and improvises from (fragile).
- **MCP server** — a live Model Context Protocol (MCP) JSON-RPC process for what is often a shell command.

`cli-registry` is the third thing: **tools-as-data**. A manifest is compiled to a
standard MCP tool descriptor; anything that already runs processes can consume
it. MCP without the server; a skill with typed parameters.

## Install

Releases ship both `cli-registry` and `cli-registry-mcp`.

### Homebrew (macOS)

```sh
brew install sdougbrown/tap/cli-registry
```

### mise (macOS and Linux)

```sh
mise use -g github:sdougbrown/cli-registry
```

### Install script (macOS and Linux)

```sh
curl -fsSL https://raw.githubusercontent.com/sdougbrown/cli-registry/main/install.sh | sh
```

The script downloads the release archive for your platform, verifies its SHA-256 checksum, and installs both binaries to `~/.local/bin` (override with `BINDIR=/usr/local/bin`).

### Linux packages (`.deb` / `.rpm`)

Download `.deb` or `.rpm` packages from [GitHub Releases](https://github.com/sdougbrown/cli-registry/releases/latest).

### Go install

```sh
go install github.com/sdougbrown/cli-registry/cmd/cli-registry@latest
go install github.com/sdougbrown/cli-registry/cmd/cli-registry-mcp@latest
```

## Quickstart

```sh
# validate a registry (load + compile, no spawn)
cli-registry validate examples/example.json

# call a tool
cli-registry run -registry examples/example.json say '{"message":"hello"}'
```

`examples/writetighter.json` registers a real tool — `writetighter`'s deterministic `lint` — so you can watch a genuine CLI (positional arg, `--kind` flag, enum) flow through the pipeline.

`examples/scratchdb.json` registers two tools over one scratch SQLite
database: `scratch_query` reads it and `scratch_exec` writes it. It is the
stdin-binding example: the SQL rides stdin, the manifest forwards
`POO_SCRATCH_DB` through an `env?:` binding (present only when the host has
it), and `session:id` resolves through the scoped resolver the host passes —
a host that cannot name the session refuses the call. Splitting read from
write lets a permission rule allow one and ask about the other.

Subscribe as an MCP server:

```sh
# on-demand stdio
cli-registry-mcp -registry examples

# shared Streamable HTTP daemon (mid-session updates supported)
CLI_REGISTRY_TOKEN=$(openssl rand -hex 16) \
  cli-registry-mcp -transport http -addr 127.0.0.1:9100 -registry examples
```

Point Claude/opencode at `url: http://127.0.0.1:9100` (bearer token) or at a
`command:` that runs `cli-registry-mcp -registry ...`.

A registry whose manifests declare availability rules is offered as a limited
tool set. Pass every declared condition as `-availability name=value`, typed by
the manifest's declaration (boolean, number, string, or a comma-separated
array):

```sh
cli-registry-mcp -registry examples \
  -availability profile_side_effecting=false \
  -availability messaging_enabled=true
```

A tool the rules leave unavailable is not listed, and calls to it are refused.
Its reason is printed to stderr, because `tools/list` has nowhere to carry it.
A missing condition is an error at startup, never a default.

The same machinery pre-registers a tool that isn't a CLI: a plain script in
any language. The contract is one sentence: stdin JSON args in, stdout JSON
result out, nonzero exit is an error with stderr as diagnostics.
`examples/fn_notes.py` (with `examples/fn.json`) is a runnable one wired to
`helpers/python/poo_fn.py`: `@tool(description)` registers the functions and
stores their descriptions, and the helper does no validation — the manifest's
`inputSchema` is the one schema the registry enforces before spawn. The
contract needs nothing but a script that reads JSON from stdin and writes
JSON to stdout (from the repo root, which the example's relative script
path assumes):

```sh
cli-registry run -registry examples/fn.json notes '{"data":{"op":"add","title":"x","body":"y"}}'
```

## Manifest

JSON, YAML, or TOML (by extension), normalized to a JSON intermediate at ingest.
See [`specs/manifest.md`](specs/manifest.md) and [`specs/argv.md`](specs/argv.md)
for the normative contract.

A manifest can also come from memory or stdin. In Go, `LoadSources` takes a
`cliregistry.Source`: an on-disk `Path`, or `Data`/`Reader` bytes labelled by
`Name` (which attributes errors and `DefinitionError.Source`). Sources merge in
one pass, so duplicate tool names fail the same way across disk and memory. The
bundled commands accept `-` wherever a registry path is expected and read one
manifest from stdin (`-` may appear once; the MCP server only on its `http`
transport, since `stdio` owns stdin):

```sh
avenor manifest cli-registry | cli-registry validate -
cli-registry run -registry - say '{"message":"hi"}' < manifest.json
```

```jsonc
{
  "version": 1,
  "tools": {
    "gh-pr-list": {
      "description": "List pull requests with optional state/limit filters",
      "command": ["gh", "pr", "list"],
      "env": { "GH_TOKEN": "env:GH_TOKEN" },   // explicit allow-list
      "timeout": "30s",
      "inputSchema": {                          // one root schema per tool
        "type": "object",
        "properties": {
          "state": { "type": "string", "enum": ["open", "closed", "merged"] },
          "limit": { "type": "integer", "minimum": 1 }
        },
        "additionalProperties": false
      },
      "bindings": [                              // args -> argv
        { "property": "state", "style": "equals", "flag": "--state" },
        { "property": "limit", "style": "space", "flag": "--limit" }
      ],
      "output": { "mode": "raw" }                 // raw | json | json-pointer
    }
  }
}
```

A tool may also declare `background`: `"never"`, `"allowed"` (the default) or
`"always"`. It tells a host that can run a call as a job outliving it whether
to offer the tool that way — `"always"` suits a command that returns as soon as
it hands work to something else. The library itself starts no job; the
declaration travels to the host on `Tool.Background`.

## Running it yourself

`Call` validates, builds the argv and spawns the command in one step. A host
that already owns an executor — a sandbox, a scrubbed environment, the
session's working directory, its own cancellation and process reaping — splits
that into `Plan`, its own run, and `Finish`:

```go
// cliregistry.WithCWD(dir) is resolved to an absolute path. Under cwd.mode:
// allow it is checked against the allowed roots; a tool with no allow scope
// leaves the directory to the host, so the request is taken as given.
p, err := reg.Plan(tool, args)
if err != nil {
    return err // *cliregistry.ValidationError: nothing was built
}
env, err := p.ResolveEnv(scrubbedLookup) // resolve `env:NAME` against the host's own view
if err != nil {
    return err
}
dir := p.Dir
if dir == "" {
    dir = sessionDir // the manifest left the directory to the host
}
out, err := executor.Run(ctx, p.Argv, p.Stdin, env, dir, p.Timeout) // your input, argv, env, cwd, lifetime
if err != nil {
    return err // the executor's own cancel, timeout or start error
}
res, err := p.Finish(out) // classifies exactly like Call
```

`Plan` touches no process and reads no environment, so an `env:NAME` (required)
or `env?:NAME` (optional — omitted when absent) reference
resolves against whatever environment the host passes to `ResolveEnv`, not the
process environment. A `session:NAME` or `scope:NAME` value is a scoped
reference: it stays
unresolved the same way, and `ResolveEnvScoped` resolves it through a resolver
the host passes, so the reference can reach values only the host's session
carries. `BenignEnv` lists the variables `Call` copies by default.
A fixed `Plan.Dir` is absolute with symlinks resolved, so an executor with its
own session base runs in the directory `Plan` validated; an empty one means the
manifest left the choice to the host. A directory that cannot be fully
resolved — missing, a dangling symlink, a loop, or unreadable — is an error
from `Plan`, not an unchecked path handed to an executor.

`Finish` classifies a completed run: it applies the tool's success exit codes
and output decoding, and returns `*cliregistry.ExecError` for a run outside
them. It does not know why a process ended, so branch on the executor's own
cancel, timeout and start errors before calling it — the same killed-process
output is a `*cliregistry.TimeoutError` through `Call` and an `*ExecError`
through `Finish`.

`Plan.Stdin` is nil when no input is bound, and otherwise points to the exact
string to write, including an empty string. A host executor must close stdin
after sending it; a nil input keeps stdin closed. The `stdin` binding can emit
an optional flag when the property is present; see [the binding spec](specs/argv.md).

`Call` runs that same plan with the library's own engine:

- the child runs in its own process group, with stdin supplied from the plan and both output streams
  captured up to 1 MiB each;
- an incomplete stdin write returns a wrapped write error if the command exits
  successfully; a failed command returns its `ExecError` instead;
- a cancelled context stops the run within milliseconds (the whole process
  group on the Linux path, only the leader on the fallback below) and returns
  `*cliregistry.TimeoutError` with `Cause` set to `ctx.Err()` (as v0.1.0
  classified it); `IsTimeout` stays true, and `IsCanceled` — or `errors.Is`
  against `context.Canceled` / `context.DeadlineExceeded` — reports the
  context cause;
- the plan's own timeout stops it the same way and returns
  `*cliregistry.TimeoutError` with a nil `Cause` (`IsTimeout`);
- on Linux every exit kills the rest of the process group, so same-group
  descendants do not outlive the call, and the group is signalled only while
  the leader's pid still names it;
- a descendant holding the capture pipes cannot turn a normal exit into a
  timeout: the pipes are drained after the group kill, bounded at 500 ms (25 ms
  on cancellation), and a drain cut at that bound sets `Truncated`;
- failures keep their output: `ExecError` carries `Stdout`, `Stderr` and
  `Truncated`, and `TimeoutError` carries the partial streams.

The lifecycle guarantees hold per process group and per platform. A descendant
that leaves the group with `setsid` survives the call; its pipe is cut at the
drain bound rather than waited on, and the output it still held is marked
truncated. Windows has no process groups here: only the direct child is killed
(on cancellation, on timeout and after exit through the handle the runtime
holds), so descendants survive. Only Linux observes the exit without reaping
the leader, which is what keeps the group id valid for a kill. A path without
that observation — every other Unix platform, and Linux when the non-reaping
observation fails — never sends a numeric group signal: timeout and
cancellation stop only the leader through the runtime's guarded process
operation, so same-group descendants may survive that path too, including on
cancellation and timeout.

## Layout

| Path | Purpose |
|---|---|
| `manifest/` | format detection, normalization, discovery, null-strip |
| `schema/` | closed-vocabulary JSON Schema compiler + validator (Option B) |
| root `cliregistry` package | Registry / Tool / Call + process engine |
| `cmd/cli-registry` | `validate` + `run` CLI |
| `cmd/cli-registry-mcp` | stdio + Streamable HTTP MCP server |
| `conformance/` | vendored umpire-spec profile fixtures (pinned) |
| `specs/` | normative manifest + argv contracts |

## Conformance

The schema validator matches the umpire-json-schema profile v1 structural subset
(`conformance/`, pinned to `umpire-spec v1.1.0-rc.2`). `make fixtures-verify`
checks the vendored fixtures' integrity; `make verify` runs the whole gate.

## Security model

- **Explicit registry** — only pre-registered surfaces are exposed; never
  auto-mirror a CLI.
- **No shell** — argv passes to `exec.Command` directly (no injection).
- **Env allow-list** — only declared variables (plus `BenignEnv`); an
  `env:NAME` passthrough must be declared, and a host that plans the call
  resolves the reference against its own (scrubbed) environment. A
  `session:NAME` reference resolves only through the resolver the host passes
  to `ResolveEnvScoped`; the library itself carries no session values.
- **cwd containment** — optional `allow` roots, canonicalized.
- **Timeout + group kill** — on the Linux path the whole process group is
  killed while the leader's pid still names it, on every exit as well as on
  cancellation and timeout. The fallback path stops only the leader, so
  same-group descendants may survive there.
- **HTTP daemon** — loopback bind by default, bearer auth, Host/Origin checks,
  1 MiB request limit.

## License

Apache-2.0. Vendored conformance fixtures retain their own upstream licensing;
see [`conformance/README.md`](conformance/README.md).
