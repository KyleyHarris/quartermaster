# quartermaster

A small gateway that shares one machine's local models fairly between the programs that use them.

How it works and how to start: https://kyleyharris.github.io/quartermaster/

**Status: v0.1.1, the local gateway.** It serves local models by weighted shares, with client
keys, local grades, the pause switch and a live view in the browser. Cloud requests come next
(D-010). Releases and their notes: https://github.com/KyleyHarris/quartermaster/releases (D-026).
See `docs/design.md` for the design and the questions it leaves open, and `docs/decisions.md`
for what has been decided and why.

## The idea

A machine that runs local language models has a few slots on each model and, sooner or later,
more than one program wanting them. quartermaster sits in front of the model server and decides
who goes next.

- **Clients are listed in a manifest, each with a weight.** When the machine is busy, slot time is
  divided by those weights. A low weight is slower and is never locked out.
- **A client asks for a role, not a model.** `general`, `fast`, `ocr` and the rest are names the
  manifest maps to whatever model or service serves them today, directly or through a local
  grade: a model and the settings it runs with.
- **Local unless the request asks for the cloud.** A request is served either on the machine or
  by a cloud model, and the client says which by the role it asks for. A cloud model serves only
  clients the manifest allows. Local models are built first, cloud models second.
- **It knows nothing about the work.** It never reads a request to decide what it is.

## Using it

```
go build -o bin/quartermaster ./cmd/quartermaster

bin/quartermaster key new app-a            # a client key, shown once, and its manifest line
bin/quartermaster key new admin            # the administration key, for pausing
bin/quartermaster key new viewer           # the viewer key, for watching the live view and nothing else
bin/quartermaster check -manifest FILE     # check a manifest and say what it defines (-json for a program)
bin/quartermaster version                  # which build this is: a release, or a commit
bin/quartermaster serve -manifest FILE -listen 127.0.0.1:PORT
bin/quartermaster serve -manifest FILE -listen 127.0.0.1:PORT -log FILE   # the log in a file, kept under 40 MiB
bin/quartermaster serve -manifest FILE -listen 127.0.0.1:PORT -ui 127.0.0.1:UIPORT  # with the live view
```

`examples/manifest.toml` is a manifest with invented names to start from. A client then sends
ordinary OpenAI-style requests to `http://127.0.0.1:PORT/v1/...`, with its key as the bearer
token and a role in the `model` field. The request log, one JSON line a request with no request
or answer text, goes to standard output, or with `-log FILE` to that file: it is moved aside at
10 MiB (`-log-mb`) and three old files are kept (`-log-keep`), so it never grows past 40 MiB.

With `-ui`, `http://127.0.0.1:UIPORT/` is the live view: who is talking to the gateway, what is
waiting and running on each model, how long things take, each client's share against its
weight, and the log as it happens. Sign in with the viewer key, or the administration key to
pause and resume. That address answers the view and nothing else, so it can be opened to other
machines while the model API stays on this one.

## Working on it

```
scripts/install-hooks.sh   # once per clone
scripts/verify.sh          # the gate: run before presenting work or committing
```

The live view's page is TypeScript in `ui/`, built into `internal/webui/dist`, which the binary
embeds and which is committed. After changing it:

```
cd ui && npm ci            # once, with the Node version in ui/.nvmrc
npm run build              # then commit internal/webui/dist with the source
```

The gate checks the page's format, types, lint and tests, and that the committed build is the
build of the source.

With engineroom, `.engineroom/up` builds and runs this checkout's gateway on its slot's port, with
its live view on the slot's `ui` port, and `.engineroom/down` stops it. The manifest it serves is your own, kept out of git at
`.engineroom/local/manifest.toml` (or wherever `QUARTERMASTER_MANIFEST` says).

Changes reach main only through a pull request whose `verify` check passed (D-025). The help
site is `site/`, published to GitHub Pages when main changes it (D-024).

## Releases

Each release is a version tag on main, with notes, checksums and programs for macOS and Linux on
the releases page (D-026, D-027). A pull request that changes what the program does adds a line
under `## Unreleased` in `CHANGELOG.md`. To release:

1. A pull request that moves those lines under a new heading, `## vX.Y.Z (date)`.
2. Once it merges, tag the merge commit with an annotated tag `vX.Y.Z` and push the tag.
3. The release workflow checks the tag is on main and has notes, runs the gate, builds, writes
   `SHA256SUMS`, records each archive's build provenance and publishes the release.

To check a downloaded archive: `sha256sum -c SHA256SUMS --ignore-missing`, and
`gh attestation verify ARCHIVE --repo KyleyHarris/quartermaster`. Version tags cannot be moved or
deleted once pushed.

This repository is public. Nothing personal may enter it: `scripts/check-personal.sh` refuses
home paths, private host names, addresses, email addresses and credentials, at commit, at push
and in the workflow. Examples use invented names.

## Licence

Source available, free for personal and noncommercial use and for small businesses: your choice
of PolyForm Noncommercial 1.0.0 or PolyForm Small Business 1.0.0. A larger company needs a
commercial licence; open an issue to ask for one. Versions up to and including commit 809c52c
were released under MIT and stay available under it. See `LICENSE` (D-021).
