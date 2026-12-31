# Security

Tier: single-user local tool.

`cssunused` is a CLI linter that reads a CSS stylesheet and scans
templates, HTML, scripts, and Go source files on a developer workstation
or in CI. It has no server, no network listener, and no credential. It
reads files and prints lines.

This file is the only threat model of the repo. A change that accepts a
risk adds it here.

## Adversaries

Most likely first:

1. The author of a change to an app. The author controls each file in
   the change, `go.mod` included. An app that runs `go test` in the same
   CI job already runs the author's code as the check user.
2. The author of a Go module that the app requires. The app compiles and
   runs the code of that module.
3. The author of a branch that a developer fetches. The developer runs
   only `cssunused` on it, with no `go test`. The report goes to the
   developer's terminal, not to the author.
4. A compromised dependency in `go.mod` or `tools.mod`.

## Not accepted

- **Code execution**: `cssunused` must not start a program that the
  content of a scanned file chooses. `go list` is the exception below.
- **A false pass**: a file that `cssunused` cannot read or parse fails
  the run.
- **A crash, an infinite loop, or unbounded CPU and memory use** from one
  malformed file. The limits on file size, parse time, and tree depth
  stay.

## Accepted risks

Resolve scanner findings in these areas as `accepted_risk` instead of
adding defensive code. The resolution note names the attacker, the
consequence, and the boundary.

- **Caller-supplied paths and symlinks**: `cssunused` reads the sheet,
  directories, and module paths that the caller passes on the command
  line. A change can put a symlink in one of those paths and make
  `cssunused` read outside the checkout. The report can then show class
  names, file names, and tokens of a Go parse error. Adversary 1 can
  read the same files from a test in CI. For adversary 3, the report
  stays on the developer's terminal. The guards that `cssunused` has
  stay, but a new way around them is out of scope.
- **Trusted workspace for `go list`**: Passing `-module` runs `go list`
  in the caller's workspace, which assumes the caller already trusts
  that repository and Go environment.
- **Terminal output**: `cssunused` prints text from scanned files with
  no escape of control characters. A hostile file can make the report
  misleading on a terminal or in a CI log. The run still exits nonzero.
- **A slow or failed run within the limits**: many files, or a long
  report, can make the check slow or fill the CI log. The boundary is
  the CI job of the author's own change.
- **Local user compromise**: An attacker who runs commands as the user
  already owns the process.
