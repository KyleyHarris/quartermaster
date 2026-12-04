# quartermaster

A small gateway that shares one machine's local models fairly between the programs that use them.

**Status: design only.** Nothing is built yet. See `docs/design.md` for the design and the
questions it leaves open, and `docs/decisions.md` for what has been decided and why.

## The idea

A machine that runs local language models has a few slots on each model and, sooner or later,
more than one program wanting them. quartermaster sits in front of the model server and decides
who goes next.

- **Clients are listed in a manifest, each with a weight.** When the machine is busy, slot time is
  divided by those weights. A low weight is slower and is never locked out.
- **A client asks for a role, not a model.** `general`, `fast`, `ocr` and the rest are names the
  manifest maps to whatever model or service serves them today.
- **Local unless the request asks for the cloud.** A request is served either on the machine or
  by a cloud model, and the client says which by the role it asks for. A cloud model serves only
  clients the manifest allows. Local models are built first, cloud models second.
- **It knows nothing about the work.** It never reads a request to decide what it is.

## Working on it

```
scripts/install-hooks.sh   # once per clone
scripts/verify.sh          # the gate: run before presenting work or committing
```

This repository is public. Nothing personal may enter it: `scripts/check-personal.sh` refuses
home paths, private host names, addresses, email addresses and credentials, at commit, at push
and in the workflow. Examples use invented names.

## Licence

MIT. See `LICENSE`.
