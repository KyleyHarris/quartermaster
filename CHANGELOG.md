# Changelog

What changed in each release of quartermaster. A pull request that changes what the program does
adds a line under Unreleased; a release moves those lines under its version (README, Releases).

## Unreleased

## v0.1.1 (2026-12-11)

The first release published by the release workflow, with programs to download.

- `quartermaster version` says which build a binary is: a release by its version, otherwise its
  commit.
- A build of a release's tag is named by the release, in `version` and in the live view, even
  when it was built from a checkout and also knows its commit.
- An install of a commit made after a release is named by that commit. It was shown as its whole
  Go pseudo-version.
- Releases are published by a workflow when a version tag is pushed, with programs for macOS and
  Linux (Apple silicon, Intel, ARM and x86), `SHA256SUMS` and a build provenance attestation for
  each archive.

## v0.1.0 (2026-12-11)

The first release: the local gateway.

- Weighted shares of each model's slots between clients listed in a TOML manifest.
- Clients ask for roles, mapped to models directly or through local grades (a model and the
  settings it runs with).
- Client keys, kept only as hashes, each allowed the roles the manifest lists.
- A limit on what each client holds waiting, refused with `queue_full` and `Retry-After` past it.
- Pause and resume with an administration key; a stop that ends waiting at once and gives running
  work 20 seconds.
- A request log of one JSON line per request, with no request or answer text, kept under 40 MiB.
- A live view in the browser on an address of its own, signed in with a viewer key.
- `check -manifest` to validate a manifest, with `-json` for setup scripts.
