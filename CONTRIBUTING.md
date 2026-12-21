# Contributing to LOOM

Start with the [README](README.md), [current state](.project/STATE.md), and
[build guide](docs/operations/installation.md). You do not need a configured
workspace, an agent account, or access to anyone else's machines to contribute.

## Issues and pull requests

Search [GitHub issues](https://github.com/Liaust/LOOM/issues) before opening
one. Include the version or commit, platform, smallest reproduction, expected
result, and actual result. Remove credentials, private paths, and user content
from logs and screenshots. Report vulnerabilities through
[SECURITY.md](SECURITY.md), not a public issue.

Small fixes can go straight to a PR. Discuss changes to ownership, dependencies,
or supported workflows in an issue before a large patch. In the PR, explain the
user-facing change, any compatibility impact, and which checks ran or were
skipped. A source build or an offline check does not establish that a deployed
system works.

## Local checks

Run the relevant package or client tests. For documentation changes, run from
the repository root:

```sh
go test ./internal/loomdocs
go run ./cmd/loom --json docs --docs-dir docs status
git diff --check
```

Check that the docs status reports no issues, inspect the affected page with
`loom docs inspect`, and follow its Markdown links as a GitHub reader. For
contributors changing the agent pack, also run
`go run ./cmd/loom agent pack validate --pack-dir ai-loom-pack`.
Use an owned, empty fixture for checks that require a database or files.
Do not run backup, restore, or deployment tests against existing data.

## License and responsibility

By submitting a contribution, you agree to provide it under [Apache-2.0](LICENSE)
unless explicitly agreed otherwise. Preserve existing attribution and notices
and submit only material you have the right to contribute. AI-assisted
contributions are welcome; the submitter is responsible for understanding and
testing the patch.
