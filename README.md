# quartermaster

A small gateway that shares one machine's local models fairly between the programs that use them.

**Status: the local gateway is built and not yet released.** It serves local models by weighted
shares, with client keys, local grades and the pause switch. Cloud requests come next (D-010).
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
bin/quartermaster check -manifest FILE     # check a manifest and say what it defines (-json for a program)
bin/quartermaster serve -manifest FILE -listen 127.0.0.1:PORT
bin/quartermaster serve -manifest FILE -listen 127.0.0.1:PORT -log FILE   # the log in a file, kept under 40 MiB
```

`examples/manifest.toml` is a manifest with invented names to start from. A client then sends
ordinary OpenAI-style requests to `http://127.0.0.1:PORT/v1/...`, with its key as the bearer
token and a role in the `model` field. The request log, one JSON line a request with no request
or answer text, goes to standard output, or with `-log FILE` to that file: it is moved aside at
10 MiB (`-log-mb`) and three old files are kept (`-log-keep`), so it never grows past 40 MiB.

## Working on it

```
scripts/install-hooks.sh   # once per clone
scripts/verify.sh          # the gate: run before presenting work or committing
```

With engineroom, `.engineroom/up` builds and runs this checkout's gateway on its slot's port and
`.engineroom/down` stops it. The manifest it serves is your own, kept out of git at
`.engineroom/local/manifest.toml` (or wherever `QUARTERMASTER_MANIFEST` says).

This repository is public. Nothing personal may enter it: `scripts/check-personal.sh` refuses
home paths, private host names, addresses, email addresses and credentials, at commit, at push
and in the workflow. Examples use invented names.

## Licence

Source available, free for personal and noncommercial use and for small businesses: your choice
of PolyForm Noncommercial 1.0.0 or PolyForm Small Business 1.0.0. A larger company needs a
commercial licence; open an issue to ask for one. Versions up to and including commit 809c52c
were released under MIT and stay available under it. See `LICENSE` (D-021).
