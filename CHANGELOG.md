# Changelog

All notable changes to this project are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions follow
[semantic versioning](https://semver.org/).

## Unreleased

### Added

- Per-tool `background` declaration: `"never"`, `"allowed"` (the default when
  absent) or `"always"`, compiled to `Tool.Background`. It tells a host that
  can run a call as a job outliving it whether to offer the tool that way;
  `"always"` fits a command that returns as soon as it hands work to something
  else. The library declares the mode and starts no job, and a value other than
  the three named fails the load as a `*DefinitionError`.
  `specs/manifest.md` states the semantics.
- `env?:NAME` optional host-environment references: parsed by
  `ParseEnvBinding` with `Reference: true, Optional: true`. Resolved against
  the host lookup like `env:NAME`, but silently omitted when absent instead
  of failing resolution. Bare `env?:` still fails closed as a missing
  reference.
- `json` binding style for `object`- and `array`-valued properties: the
  value is serialized with JSON and supplied to the child's stdin, with the
  schema's constraints applied and no added byte limit. At most one stdin
  or json binding per tool (one shared stdin slot), a `json` binding on any
  other kind — branch kinds such as `oneOf` included — is a compile-time
  rejection, and key order is deterministic (sorted, per Go's JSON encoding).
  `specs/argv.md` states the semantics.
- `ParseEnvBinding(name, value string) EnvBinding`: the parse one manifest
  env entry goes through — `env:NAME` host reference, `session:NAME`
  scoped reference, `scope:NAME` scoped reference, anything else a
  literal. A host that reads manifests itself
  builds its bindings with it, so a value means the same thing on every
  path.
- `scope:NAME` manifest env values: a scoped reference the host resolves
  through the same `ScopedResolver` path as `session:NAME`, with the
  host validating the name against the tool's declared scope.
  `ParseEnvBinding` parses it beside the `env:` and `session:` prefixes,
  and the binding reports it with `Scope` set to `scope`.
- `Registry.EnvBindings(tool string) ([]EnvBinding, bool)`: the env bindings
  the named tool's manifest declares, in name order and unresolved — the
  bindings `Plan` resolves, so a host that validates references when the
  manifests load asks the same question the resolution does.
- Scoped environment references: a manifest env value written `session:NAME`
  is now a reference to a named scope rather than a literal, and resolves
  through a `ScopedResolver` the host passes to the new `Plan.ResolveEnvScoped`
  (`Plan.ResolveEnv` refuses it, as there is no resolver to ask). The library
  knows the `session:` prefix, not what a session is — the host that passes
  the resolver decides which values the session scope carries. `EnvBinding`
  grew a `Scope` field (`""` for an `env:NAME` host reference, `"session"`
  for a `session:NAME` one), and both reference kinds stay unresolved in
  `Plan.Env` until the host resolves them. `Call` takes the same resolver
  through a new `WithScopedResolver` option; without it, a call of a tool
  whose manifest declares a scoped reference fails closed.
- `helpers/python/poo_fn.py`: a stdlib-only Python (3.9+) helper for
  fn-tool authors. `@tool(description)` registers the functions and stores
  their descriptions, and `main()` reads the JSON args from stdin,
  dispatches on the `op` key, and writes the JSON result to stdout. The
  helper does no validation — the registry does that before spawn, and the
  manifest's `inputSchema` is the single schema declaration.
- `examples/fn_notes.py` + `examples/fn.json`: a runnable in-memory notes
  fn tool wiring the helper to the `json` binding style and
  `output.mode: json`, with a manifest-load test.

### Changed

- **Breaking:** a manifest env value that begins with `session:` used to pass
  through as a literal; it is now a scoped reference. A manifest that relied
  on such a literal must rewrite it (for example with the value itself), and
  a call through `Call` without `WithScopedResolver` now fails where it used
  to run. Resolution of the new reference form fails closed everywhere:
  `Plan.ResolveEnv`, `Plan.ResolveEnvScoped` with a nil resolver, and `Call`
  without `WithScopedResolver` all refuse a scoped reference rather than
  passing one through unresolved.
- **Breaking:** the same applies to the new `scope:` prefix — a manifest env
  value that begins with `scope:` used to pass through as a literal (the
  prefix did not exist); it is now a scoped reference that fails closed the
  same way.

- **Breaking:** unknown keys in a tool body now fail the load (a
  `*DefinitionError` naming the key, the tool, and the manifest file) instead
  of being silently discarded. A typo such as `inputRule` for `inputRules`
  used to drop the whole configuration the key carried. This brings tool-body
  decoding in line with the manifest spec, which already mandates
  `DisallowUnknownFields` at ingest, and with the envelope's own strict
  decode. Manifests that load today with a misspelled key will stop loading;
  the error names the key to fix. The spec's derived `name` field is accepted
  when it matches the tool's key, and a mismatch fails the load naming both.
- `DefinitionError` carries the manifest file the tool was defined in, so
  every tool-body compile failure in a multi-file load names the file to fix,
  not only the unknown-key rejection.

## v0.1.1 — 2026-10-23

Lets a host run a registered CLI through its own executor instead of the
library's, and makes the library's own execution stop, reap and report.

### Added

- `Registry.Plan` and `Plan`: validate args and build the command (argv, env
  bindings, working directory, timeout) without touching a process or reading
  the host environment.
- `EnvBinding`, `Plan.Env` and `Plan.ResolveEnv`: manifest `env:NAME`
  references stay unresolved in the plan, so a host resolves them against its
  own (possibly scrubbed) environment.
- `BenignEnv`: the variables `Call` copies from the host by default.
- `Output` and `Plan.Finish`: classify a host-captured run exactly as `Call`
  does — success exit codes, output decoding, `ExecError`.
- `TimeoutError.Cause` and `TimeoutError.Unwrap`: a run stopped by the
  caller's context is still reported as `*TimeoutError`, with `Cause` set to
  `ctx.Err()` and `Unwrap` returning it, so `IsTimeout` keeps working next to
  `errors.Is(err, context.Canceled)` and
  `errors.Is(err, context.DeadlineExceeded)`.
- `IsCanceled(error)`: reports whether an error carries the end of the
  caller's context (`context.Canceled` or `context.DeadlineExceeded`), which is
  how a context-terminated run is told apart from the plan's own timeout now
  that both are `*TimeoutError`.
- `ExecError.Stdout` and `ExecError.Truncated`; `TimeoutError.Stdout`,
  `TimeoutError.Stderr` and `TimeoutError.Truncated`.
- `TimeoutError.Timeout`, the correctly spelled timeout duration.

### Changed

- Security fix: a value that a `style: space` binding emits as its own argv
  element after its flag — every element of an array bound that way included —
  is now refused as a `*ValidationError` when it begins with `-`, `-` and `--`
  and negative numbers included, before anything is built. Such a value sits
  where the command parses options, so a call could enable a flag the manifest
  never declared (`--color --recursive`) or consume a `--` delimiter; v0.1.0
  accepted it and passed it through. The issue names the property and has
  `Source` `argv-binding` and `Code` `separateValueDash`. Bind the property
  with `style: equals` (`--flag=<value>`) to pass a value that begins with a
  dash; `equals` and the attached `short` form are unaffected, and positional
  values keep their `--` escape. `specs/argv.md` states the rule.
- `Registry.Call` is now `Plan` plus the library's own process engine; callers
  that do not plan observe the same behavior apart from the fixes below.
- On Linux the rest of the process group is killed after any exit, so
  same-group descendants no longer survive a normal exit, and the group is
  signalled only while the leader's pid still names it. Windows kills only the
  direct child. A path without a non-reaping exit observation — other Unix
  platforms, and Linux when the observation fails — never sends a numeric
  group signal: timeout and cancellation stop only the leader through the
  runtime's guarded process operation, so same-group descendants may survive
  there, including on cancellation and timeout.
- A descendant that holds the capture pipes no longer turns a normal exit into
  a timeout; the pipe drain is bounded instead. A drain cut at that bound, like
  a failed capture read, sets `Truncated`, so a short stream is never reported
  as complete output.
- A fixed working directory (`WithCWD`, or the manifest's first allowed root)
  is resolved to an absolute path with symlinks resolved when `Plan` validates
  it, and `Plan.Dir` and `Call` both use that path, so a host executor with a
  different session base runs in the directory that was validated. Containment
  is checked on the resolved directory. An empty `Plan.Dir` still means "the
  host decides".
- A `WithCWD` directory that cannot be fully resolved — it does not exist, is
  a dangling symlink, loops, or cannot be read — is now an error from `Plan`
  (and therefore `Call`). A missing directory used to be accepted as a lexical
  suffix and fail later at spawn; planning now requires it to exist and be
  resolvable, so a symlink to a not-yet-created outside target is rejected
  instead of being run through after the host creates the target.
- `WithCWD` is accepted for a tool whose manifest leaves the working directory
  to the host (`cwd.mode: inherit`, or no `cwd` scope at all); it used to be
  rejected as though the request were an unauthorised allow-scope one.
- A cancelled call drains the capture with a 25 ms bound instead of the 500 ms
  a normal exit or a timeout gets, so cancellation returns promptly even when a
  descendant that left the process group still holds the pipes.
- A context that has ended — cancelled, or already past its deadline when the
  call starts — stops the run and returns `*TimeoutError`, the type v0.1.0
  returned, with `Cause` set to `ctx.Err()`; `IsTimeout` stays true for it and
  `IsCanceled` reports the context cause. The Linux path kills the group; the
  reap-first fallback stops only the leader. An already-ended context returns
  without spawning a process.
- A manifest `timeout` that is zero or negative is now an error at load
  (`invalid timeout "0s": must be positive`, reported as a
  `*DefinitionError`), instead of loading a tool that never times out. v0.1.0
  armed the watchdog unconditionally, so such a manifest returned a
  `*TimeoutError` at once; the new build refuses it before any call. A
  non-positive `WithTimeout` override is still ignored, as in v0.1.0.

### Fixed

- A bare `env:` binding is a missing-reference error again, as in v0.1.0,
  instead of becoming an empty literal. `EnvBinding.Reference` records that a
  binding is a reference, so an empty `From` can no longer mean "literal".
- A `style: space` array binding emitted its flag once before the element loop
  and again for every element (`--tag --tag one --tag two`); each element now
  emits `--flag <element>`, and an empty array emits nothing. `specs/argv.md`
  is updated to match.

### Deprecated

- `TimeoutError.Timout` — use `Timeout`. Both fields are set.
