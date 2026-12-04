# quartermaster

A gateway that shares one machine's local models between client programs by
weighted shares. Decisions live in `docs/decisions.md`; the design in `docs/design.md`.

## Rules specific to this repo

- **No personal data, ever.** This repository is public and git history cannot be taken back. No
  machine names, network addresses, user names, home paths, account names, project names or
  credentials belonging to a real setup: not in code, tests, fixtures, examples, docs
  or commit messages. The repository stands alone and refers only to public things: never to a
  private repository, project, configuration or machine. A real setup lives in its own manifest
  outside this repository. Tests and examples use invented names (`app-a`, `host.example`). A
  commit's author and committer are public by intent and are not covered (D-007).
- **Nothing says where anything came from.** A decision states the problem in general terms. No
  account of who asked, what it was built for or what it was compared with.
- **The check is mechanical and is never bypassed.** `scripts/check-personal.sh` runs from the
  git hooks in `.githooks/` (enabled by `scripts/install-hooks.sh`), from `scripts/verify.sh` and
  from the workflow. A commit made with the hooks skipped is a defect. A shape the check should
  refuse and does not is fixed in the check, with a test, in the same change.
- **The gateway knows nothing about the work** (D-001). A change that makes it read a request to
  decide what the request is for is a change to that decision, raised before it is built.
- **Request and answer text is never logged.** The log holds who, which role, how long and how
  many tokens.

## The gate

`scripts/verify.sh` checks and never rewrites: the hooks are installed, no file carries personal
details, the check's own tests pass, scripts parse, and once Go code exists, `gofmt`, `go vet`
and `go test`. Run it before presenting work and before any commit.

<!-- rhythm: propagated from global CLAUDE.md -->
## Working rhythm (resumable sessions)

- Work proceeds in **units**, not atoms: a unit is a coherent change sharing one mental model,
  run to verified completion (the gate passes) in one context.
- The durable handoff between sessions is the per-branch plan file at
  `.claude/local/plans/<branch-slug>.md`: what is DONE, the exact NEXT steps, and the resume
  pointer. Durable design decisions are promoted to committed docs (`CLAUDE.md`,
  `docs/decisions.md`, `docs/design.md`), not left in the plan file.
- **Handback:** at the end of a unit the change is left uncommitted for review, with the draft
  commit message presented as the brief. Commits happen only on an explicit request.
- At the end of a verified unit the session emits `UNIT COMPLETE` and recommends `/clear`. Mid-unit,
  when stale exploration is heavy, it emits `CONTEXT HEAVY` and suggests `/compact`, never `/clear`.
- **Resumption:** on a new session or "resume", read the current branch's plan file, restate the
  current unit in a line, ask what is waiting on a decision, and continue from the resume pointer.
