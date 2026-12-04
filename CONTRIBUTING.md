# Contributing

Thank you for helping with the Authentic Memory Hashing Tool (`gami-hash`). It is a small tool with a
narrow job, and most of what follows exists to keep it that way.

## Before you start

Read the [version 1 product contract](docs/V1-PRODUCT-CONTRACT.md). It is short, and it states what the
tool does and what it does not do. The rules that most often decide whether a change can be accepted:

- **Read-only on the source.** Source files are opened read-only. The tool never modifies, moves or
  deletes a file, and never writes into the selected folder.
- **Nothing leaves the machine.** No account, upload, telemetry, automatic update or background
  service. A network feature needs a new contract and a security review.
- **Technical metadata only.** The manifest holds path, size, hash and modification time. No absolute
  paths, usernames, accession numbers or descriptive metadata.
- **No unreliable checksum.** A file that cannot be read, or that changes while it is read, is
  reported and left out.
- **No feature beyond the manifest.** The contract lists its non-goals. A new capability needs a
  change to the contract and a reason first.

If your idea touches the contract, open an issue before writing code.

## Reporting a bug or proposing a change

Open a GitHub issue. Say what you expected, what happened, and how to see it: the operating system and
its version, the version of the tool, whether you used the GUI or the CLI, the kind of storage (local
disk, removable disk, network share, cloud folder), and the lines of the `_errors.log` file if one was
written.

Do not attach files from a real collection, and remove institution names from paths before you post
them.

**Security problems are the exception.** Do not open a public issue. Contact Authentic Memory
privately.

<!-- TODO: add the private contact address, or enable GitHub private vulnerability reporting. -->

## Setting up

The tool has one hashing engine, written in Go, and two interfaces: a native WPF application on
Windows, in [windows/GamiHash.Windows/](windows/GamiHash.Windows/), and a Wails application on Linux
and macOS, with its frontend in [frontend/](frontend/).

You need the Go version named in [go.mod](go.mod). Beyond that it depends on what you work on:

- **Windows interface and installer:** the .NET SDK version named in [global.json](global.json), and
  NSIS.
- **Wails interface:** Node.js 24. On Linux, also the GTK 3 and WebKitGTK 4.1 development packages.

The Go code embeds the built frontend, so build it once before you run the Go tests:

```bash
cd frontend
npm ci
npm run build
```

The build commands for a release are in the [README](README.md) and in [VERIFY.md](VERIFY.md).

## Making a change

### Branches

Cut your branch from `main` and open your pull request against `main`. Name the branch after the kind
of change and its subject, for example `fix/linux-icon-sizes` or `feat/linux-desktop-release`.

Only a maintainer merges into `main`.

### Documentation comes with the code

A change to behaviour is not finished until the documents say the same thing as the code. The index
is [docs/README.md](docs/README.md).

- **The contract** ([docs/V1-PRODUCT-CONTRACT.md](docs/V1-PRODUCT-CONTRACT.md)) states what the tool
  does. If you change a rule, change the contract in the same pull request.
- **Verification** ([VERIFY.md](VERIFY.md)) says how a release is checked and what that check does
  and does not establish.
- **Acceptance** (the `*-ACCEPTANCE.md` files in [docs/](docs/)) records what was tested on a real
  machine, with the evidence in [docs/evidence/](docs/evidence/). Record what was not tested
  honestly. It is not a pass.
- **The README, the [archivist guide](docs/ARCHIVIST-GUIDE.md) and the
  [IT summary](docs/WHAT-THIS-TOOL-DOES.md)** describe the tool to the people who run it. A change to
  the workflow, the CLI flags, the output files or the exit codes changes them too.

### Tests

From the repository root, after building the frontend:

```bash
go test ./...
node --test scripts/create-download-manifest.test.mjs
```

From `frontend/`:

```bash
npm run check
```

On Windows, if you changed the WPF application:

```powershell
dotnet build .\windows\GamiHash.Windows\GamiHash.Windows.csproj -c Release
```

All of them must pass. On a pull request, CI runs only the dependency checks (`npm audit` and
`govulncheck`); the tests run in CI when a release is built, so run them yourself before you open a
pull request.

In short:

- A test creates the files it needs in a temporary directory and removes them afterwards. No test
  reads or writes outside it.
- Anything that touches the source tree gets a test that the tree is unchanged afterwards.
- Every "skipped and reported" case gets a test.
- Tests in `_windows_test.go` files run only on Windows. Say in the pull request which operating
  systems you ran the tests on.

Tests cannot judge how the interface looks or reads. If you change either one, run the built
application, walk through the whole workflow, and say in the pull request which operating systems you
used.

### Code

- The hashing engine in [internal/engine/](internal/engine/) is plain Go and knows nothing about
  either interface. Keep it that way.
- The two interfaces follow the same workflow, the one in the contract. A change to a step or to its
  wording changes both.
- The frontend is TypeScript in `strict` mode, without a framework.
- The tool writes only the files listed under "Files written" in the [README](README.md). A new file
  needs a change to the contract.
- Comments explain why a rule exists.

### Dependencies

The tool has few dependencies, and adding one needs a good reason. If you add or update one:

- commit `go.sum` and `frontend/package-lock.json`;
- check that the dependency checks in
  [security-checks.yml](.github/workflows/security-checks.yml) (`npm audit` and `govulncheck`) still
  pass on your pull request.

### Commits

Use a short prefix that says what kind of change it is, as the history does:

```
feat: complete Authentic Memory Hashing Tool rebrand
docs: reconcile cross-platform acceptance and release guidance
build: update Go to 1.27.4
```

### Pull requests

Before you ask for a review, check that:

- [ ] the branch is cut from `main` and the pull request targets `main`;
- [ ] the Go tests, the script test and the frontend check pass, and the WPF build if you touched it;
- [ ] the contract, the verification and the acceptance documents are updated where needed;
- [ ] a change to an interface's look or wording has been seen in the built application;
- [ ] the README and [VERIFY.md](VERIFY.md) still describe what the code does.

Keep a pull request to one subject. Explain what changed and why, and what you did not check.

## Wording

The tool is used in memorial and archival work, by archivists and historians, not IT staff. Write
plainly and calmly, without jargon and without a marketing voice, and never claim more than has been
verified. This applies to the text of both interfaces, code comments and documentation.

## Licence

The project is under the [Apache License 2.0](LICENSE). As that licence states in section 5, any
contribution you submit is under the same licence, unless you say otherwise in writing.

Third-party material must be compatible with it. If you add any, name it and its licence in
[NOTICE](NOTICE), declare its path in [REUSE.toml](REUSE.toml), and add the licence text to
[LICENSES/](LICENSES/) if it is not there yet.
