## What changed

<!-- One logical change. Link the issue if there is one. -->

## How it was verified

<!-- Commands you ran and their result, e.g. `go test -count=1 ./...`, `JVMUP_INTEGRATION=1 go test -count=1 ./internal/extract/...`, `./jvmup testdata/...`. -->

## Checklist

- [ ] `gofmt -l .` prints nothing, `go vet ./...` and `go test -count=1 ./...` pass
- [ ] Tests cover the change (unit test, fixture or plugin test)
- [ ] Docs updated (`docs/`, plugin README) and `scripts/gen-llms-full.sh` run
- [ ] `CHANGELOG.md` updated under "Unreleased" for user-visible changes
