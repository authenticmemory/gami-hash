# Contributing

Thank you for helping with GAMI Hash, the Authentic Memory hashing tool. It is a small tool with a
narrow job, and most of what follows exists to keep it that way.

## Before you start

Read the [version 1 product contract](docs/V1-PRODUCT-CONTRACT.md). It is the normative description of
what the tool does, and it takes precedence over every other document. The rules that most often
decide whether a change can be accepted:

- **Read-only on the source.** Files are opened read-only. The tool never modifies, moves or deletes a
  file, and never writes into the scanned folder.
- **Nothing leaves the machine.** The hashing engine has no upload and no telemetry, and needs no
  account.
- **Technical metadata only.** The manifest holds path, size, hash and modification time. No accession
  numbers and no institution-specific logic.
- **Errors never abort a run.** A file that cannot be read is logged and skipped, never given an
  unreliable checksum.
- **No feature beyond the manifest.** A new capability needs a change to the contract and a reason
  first.

Decisions that were weighed and recorded are in [docs/decisions/](docs/decisions/). If your idea
touches the contract or one of those decisions, open an issue before writing code.

## Reporting a bug or proposing a change

Open a GitHub issue. Say what you expected, what happened, and how to see it: the operating system and
its version, the version of the tool, whether you used the GUI or the CLI, the kind of storage (local
disk, removable disk, network share), and the lines of the `_errors.log` file if one was written.

Do not attach files from a real collection, and remove institution names from paths before you post
them.

**Security problems are the exception.** Do not open a public issue. Contact Authentic Memory
privately.

<!-- TODO: add the private contact address, or enable GitHub private vulnerability reporting. -->

## Setting up

You need the Go version named in [go.mod](go.mod), and Node 24 or later. The Go code embeds the built
frontend, so build the frontend first:

```bash
cd frontend
npm ci
npm run build
```

On Linux the GUI also needs the GTK 3 and WebKitGTK 4.1 development packages, and Go commands need
`-tags webkit2_41`. Building the packaged GUI needs Wails v2.15.0. The build commands for each platform
are in the [README](README.md) and in [VERIFY.md](VERIFY.md); do not use the legacy `build.sh` for GUI
releases.

## Making a change

### Branches

Cut your branch from `main` and open your pull request against `main`. Name the branch after the kind
of change and its subject, for example `fix/linux-icon-sizes` or `feat/linux-desktop-release`.

Only a maintainer merges into `main`.

### Documentation comes with the code

A change to behaviour is not finished until the documents say the same thing as the code:

- **The contract** ([docs/V1-PRODUCT-CONTRACT.md](docs/V1-PRODUCT-CONTRACT.md)) states what the tool
  does. If you change a rule, change the contract in the same pull request.
- **Decisions** ([docs/decisions/](docs/decisions/)) are for reversals and for tradeoffs with a
  condition that would reverse them. Add a numbered entry, with the date, when you make one.
- **Verification status** ([VERIFY.md](VERIFY.md)) says what has been established about a release and
  what has not. Record what was not checked honestly. It is not a pass.
- **Evidence** ([docs/evidence/](docs/evidence/)) holds what was observed on a real machine: the
  build, the command and the result.
- **The README and the [archivist guide](docs/ARCHIVIST-GUIDE.md)** describe the tool to the people
  who run it. A change to the wizard, the CLI flags, the output files or the exit codes changes them
  too.

### Tests

From the repository root, after building the frontend:

```bash
go test -count=1 -timeout=5m ./...
node --test scripts/create-download-manifest.test.mjs
```

From `frontend/`:

```bash
npm run check
```

All three must pass. On a pull request, CI runs only the dependency checks (`npm audit` and
`govulncheck`); the tests run in CI when a release is built, so run them yourself before you open a
pull request.

In short:

- A test creates the files it needs in a temporary directory and removes them afterwards. No test
  reads or writes outside it.
- Anything that touches the source tree gets a test that the tree is unchanged afterwards.
- Every "skipped and logged" case gets a test.
- Tests in `_windows_test.go` files run only on Windows. Say in the pull request which operating
  systems you ran the tests on.

Tests cannot judge how the wizard looks or reads. If you change the GUI, run the built application,
walk through the whole wizard, and say in the pull request which operating systems you used.

### Code

- The hashing engine in [internal/engine/](internal/engine/) is plain Go and knows nothing about the
  GUI. Keep it that way.
- The frontend is TypeScript in `strict` mode, without a framework.
- The text the user sees is in [internal/i18n/](internal/i18n/) and in the wizard source,
  [frontend/src/main.ts](frontend/src/main.ts). Do not scatter it further.
- The tool writes only the files listed under "Files it writes" in the [README](README.md). A new
  file needs a change to the contract.
- Comments explain why a rule exists.

### Dependencies

The tool has few dependencies, and adding one needs a good reason. If you add or update one:

- pin the exact version, and commit `go.sum` and `frontend/package-lock.json`;
- check that the dependency checks in
  [security-checks.yml](.github/workflows/security-checks.yml) (`npm audit` and `govulncheck`) still
  pass on your pull request.

### Commits

Use a short prefix that says what kind of change it is and where, as the history does:

```
feat(windows): enforce storage classification and consent
docs(windows): record AppContainer Phase 1 stop decision
```

### Pull requests

Before you ask for a review, check that:

- [ ] the branch is cut from `main` and the pull request targets `main`;
- [ ] the Go tests, the script test and the frontend check pass;
- [ ] the contract, the decisions and the verification status are updated where needed;
- [ ] a change to the wizard's look or wording has been seen in the built application;
- [ ] the README and [VERIFY.md](VERIFY.md) still describe what the code does.

Keep a pull request to one subject. Explain what changed and why, and what you did not check.

## Wording

The tool is used in memorial and archival work, by archivists and historians, not IT staff. Write
plainly and calmly, without jargon and without a marketing voice, and never claim more than has been
verified. This applies to the wizard's text, code comments and documentation.

## Licence

The project is under the [Apache License 2.0](LICENSE). As that licence states in section 5, any
contribution you submit is under the same licence, unless you say otherwise in writing.

Third-party material must be compatible with it. If you add any, name it and its licence in
[NOTICE](NOTICE), declare its path in [REUSE.toml](REUSE.toml), and add the licence text to
[LICENSES/](LICENSES/) if it is not there yet.
