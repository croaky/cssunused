# Security

Tier: single-user local tool.

`cssunused` is a CLI linter that reads a CSS stylesheet and scans
templates, HTML, scripts, and Go source files on a developer workstation
or in CI.

## Adversaries

1. Malformed CSS or source files that cause panics, infinite loops, or
   unbounded CPU and memory use during parsing.
2. A compromised dependency in `go.mod` or `tools.mod`.

## Accepted risks

Resolve scanner findings in these areas as `accepted_risk` instead of
adding defensive code:

- **Caller-supplied paths and symlinks**: `cssunused` reads the sheet,
  directories, and module paths that the caller passes on the command
  line. Path confinement and symlink TOCTOU guards on caller inputs are
  out of scope.
- **Trusted workspace for `go list`**: Passing `-module` runs `go list`
  in the caller's workspace, which assumes the caller already trusts
  that repository and Go environment.
- **Local user compromise and terminal output**: An attacker who runs
  commands as the user already owns the process. `cssunused` prints
  report lines directly to stdout and stderr.
