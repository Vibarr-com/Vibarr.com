# Contributing to Vibarr

Thank you for helping. This page says how to report a problem, how to build Vibarr and what a change must pass.

## Report a problem or ask for a feature

Open an issue at https://github.com/Vibarr-com/Vibarr.com/issues. Please include the Vibarr version, how you run it
(Docker, Unraid, Windows, macOS, Linux or FreeBSD) and the steps that show the problem. Leave out passwords, API
keys and addresses of your own servers.

A security problem does not go in a public issue. [SECURITY.md](SECURITY.md) says how to report it privately.

## Build and run

You need Go (the version in `go.mod`, or newer) and Node.js 22.

```bash
cd frontend && npm ci && npm run build && cd ..
CGO_ENABLED=0 go build -o bin/vibarr ./cmd/vibarr
./bin/vibarr --host 127.0.0.1 --port 9799 --config-dir /tmp/vibarr-dev
```

`--config-dir` keeps your test copy apart from a Vibarr you really use: its databases go in that folder and its
suggested library and downloads folders in `/tmp/vibarr-dev-data`. `--host 127.0.0.1` keeps it off your network.

The web interface is built into the program. `npm run build` writes it to `internal/web/dist`; do not commit what
the build writes there.

## What a change must pass

These are the checks the project's own build runs on every change:

```bash
# web interface (run in frontend/)
npm test
npm run check
npm run build          # must finish without warnings

# program (run in the top folder)
gofmt -l cmd internal  # must print nothing
go vet ./...
GOOS=windows go vet ./...
go test -race -count=1 -timeout 30m ./...
```

The full Go test run takes a long time. While you work, run the package you changed, for example
`go test -race -count=1 ./internal/config/`.

## Rules for changes

- **Security first.** Every API route needs a signed-in user unless it is on the short public list, and a test
  fails when a route is added without saying who may call it. A new or changed route comes with tests for an
  owner, a member, a kid profile and a visitor who is not signed in.
- **Secrets never leave.** Passwords, API keys, provider logins and Live TV links are not written to logs and not
  sent back by the API. Tests use made-up values only.
- **No data loss.** A change must not risk the database, the library or a running download. Prove a fix with a test
  that fails without it.
- **Seven languages.** A new text in the web interface gets a translation in every file under
  `frontend/src/lib/locales/` (German, Spanish, French, Italian, Japanese, Dutch, Portuguese). A test compares them.
- **Forms.** Every input, select and text area has an `id` and a `name`.
- **Docs.** A new `VIBARR_*` environment variable is explained in `README.md`. A test fails when one is missing.
- **Test media** must be freely licensed or generated.

## Licence

Vibarr is GPL-3.0 (see [LICENSE](LICENSE)). Changes you send are published under the same licence.
