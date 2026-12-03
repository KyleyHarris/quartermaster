# Decisions

Append-only and in id order. Each entry records what was decided, the options weighed and why the
others lost. Status is **Decided** or **Proposed** (written down for review, not yet agreed).

## D-001 A generic gateway that knows nothing about the work

**Status:** Decided, 2026-12-03.

quartermaster sits between any number of client programs and the model servers on one machine.
It knows clients, roles, weights and backends. It does not know what a request is for.

- **Considered: a harness built around named jobs** (reading receipts, sorting mail, filing
  issues). Lost because those jobs may never be built, may live inside one another, or may not use
  a local model at all. A tool shaped around them is concrete where it should be generic, and each
  new job would mean changing the gateway.
- **Considered: no gateway, clients call the model server directly.** Lost because the model
  server serves first come, first served, has one name per loaded model, and keeps no record of
  who used it. Nothing then decides who goes next when the machine is busy.

Consequence: what a request means, which role suits it and whether it is private are things the
client states. The gateway never infers them.

## D-002 A client asks for a role, never a model

**Status:** Decided, 2026-12-03.

A role is a named capability: `general`, `fast`, `embed`, `ocr`, `photo`. The manifest maps each
role to a backend, a model and default settings. Several roles may map to one loaded model.

- **Considered: clients name models.** Lost because changing a model would mean changing every
  client, and a client would have to know each model's settings.
- **Considered: a few broad roles only.** Lost because a specific role can later move to a
  better-suited model, or to a service that is not a language model at all, without any client
  changing. A broad role cannot be split afterwards without touching its callers.

## D-003 Weighted shares, never strict priority

**Status:** Decided, 2026-12-03; the two additions at the end decided 2026-12-04.

When a model's slots are full, the next free slot goes to the waiting client furthest below its
share. Shares come from weights in the manifest. A client with no waiting work gives its share
to the others. A low weight is slower and is never stopped.

- **Considered: strict priority** (a higher client always goes first). Lost because sustained
  high-priority work would lock a low-priority client out for as long as it lasts.
- **Considered: interrupting a running request for a more urgent one.** Lost for the same reason
  in another form: the interrupted client's work is thrown away.

**Decided with it:** work is counted by time used on a slot, not by number of requests, so long
requests cannot crowd out short ones; and a request may lower its own weight, never raise it.

## D-004 Private unless stated otherwise

**Status:** Decided in principle, 2026-12-03; the details below decided 2026-12-04.

A cloud model may serve work that is needed fast and is not private. Everything else stays on the
machine.

**Details:**

- A request leaves the machine only if the manifest allows its client to use a cloud backend. The
  default is that it may not, so a mistake in the manifest keeps data local.
- A request may mark itself private. It can tighten what the manifest allows, never loosen it.
- A cloud-allowed request overflows to a cloud backend when its local wait would pass a set time.
- The manifest carries a spending limit. Once reached, everything queues locally again.

- **Considered: the gateway judges whether text is private.** Lost because that is knowledge of
  the work (D-001), and a wrong guess sends private data out.

## D-005 Cloud roles name a level of capability

**Status:** Decided, 2026-12-04 (proposed 2026-12-03).

A client that wants a cloud model asks for a level, such as `cloud-light`, `cloud` or
`cloud-deep`, and the manifest maps each level to a model and an effort setting. Overflow from a
local role goes to the nearest level. The most capable level is used only when asked for by name.

- **Considered: one cloud model for everything.** Lost because the cost and speed of the levels
  differ widely, and most overflow work needs the least of them.

Not in the first version: handing a whole multi-step task to an agent. The gateway carries single
requests.

## D-006 Written in Go, as one program

**Status:** Decided, 2026-12-04 (proposed 2026-12-03).

- One binary with no runtime to install, a streaming reverse proxy in the standard library, and
  cheap handling of many waiting requests.
- **Considered: an existing proxy.** The ones examined offer role names and client keys but
  serve first come, first served or mark their priority feature as not for production, and none
  offers weighted shares, a pause switch or a non-model backend. The missing part is the small
  part, so it is built here.

## D-007 Public, and nothing personal may enter

**Status:** Decided, 2026-12-03.

The repository is public. No home path, host name, address, account, credential or private
project name may reach a commit: git history cannot be taken back.

- The shapes such details take are refused mechanically by `scripts/check-personal.sh`, run by
  the git hooks in `.githooks/`, by `scripts/verify.sh` and by the workflow on every push.
- A private name with no recognisable shape is the author's responsibility. Examples use invented
  names (`app-a`, `host.example`).
- **Considered: a written rule only.** Lost because a rule that depends on memory fails silently,
  and the failure cannot be undone.

## D-008 MIT licence, held by the quartermaster authors

**Status:** Decided, 2026-12-04.

Anyone may use, change and redistribute the code, in any project, with the copyright notice kept.
The notice names "the quartermaster authors", not a person: who wrote what is in the git history,
and the repository names no one (D-007).

- **Considered: Apache 2.0.** Lost because its patent grant and notice rules add obligations a
  small tool does not need, and the aim is the least friction for anyone who wants to use it.
- **Considered: a copyleft licence (GPL, MPL).** Lost because it limits who can use the code,
  which is the opposite of the aim.
