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

**Amended, 2026-12-04:** nothing leaves the machine unless the request asks for it.

- A request runs locally unless it asks otherwise. Privacy is the default, so a request no longer
  marks itself private.
- Overflow happens only when the request asks for it and the manifest allows its client the
  cloud. The manifest sets what is possible; the request decides whether to use it.
- A request may ask for a cloud level directly, under the same manifest permission.
- At the spending limit, a request for a cloud level is refused with an error that says why.
  Whether to send it again to a local role is the client's decision, not the gateway's (D-001). A
  request that asked to overflow keeps waiting locally, since it asked for a local role first.
  This replaces "once reached, everything queues locally again", which now holds for overflow
  only.
- When the provider fails a request (a rate limit, an overload, a refusal), a request that
  overflowed goes back into the local queue it came from, since it asked for a local role first.
  It does not overflow again, so a provider that keeps failing cannot send it round in a loop, and
  its place in the queue is settled by its client's share like any waiting request (D-003). A
  request that asked for a cloud level gets the error, as at the spending limit.

**Overflow deferred, 2026-12-04:** overflow is a future feature and is not built now (D-010).
What is recorded above about it stands as its intended shape. What is built is the rest: a
request runs locally unless it asks for a cloud level, the manifest's permission, and the error a
request for a cloud level gets when the provider fails.

**Spending limit dropped, 2026-12-04:** the gateway keeps no spending limit. The cloud models are
reached through a paid subscription, whose own limits are the only ones; a request refused under
them is a provider failure, and the client gets the error like any other. This replaces "the
manifest carries a spending limit" and the refusal at the limit above.

- **Considered: a spending limit kept by the gateway.** Lost because a subscription is not paid
  by the token, so there is nothing for the gateway to count that the provider does not already
  limit.

## D-005 Cloud roles name a level of capability

**Status:** Decided, 2026-12-04 (proposed 2026-12-03).

A client that wants a cloud model asks for a level, such as `cloud-light`, `cloud` or
`cloud-deep`, and the manifest maps each level to a model and an effort setting. Overflow from a
local role goes to the nearest level. The most capable level is used only when asked for by name.

- **Considered: one cloud model for everything.** Lost because the cost and speed of the levels
  differ widely, and most overflow work needs the least of them.

Not in the first version: handing a whole multi-step task to an agent. The gateway carries single
requests.

**Amended, 2026-12-04:** overflow keeps a request at the same level.

- The manifest defines the levels, and so what each level means to the gateway's clients: a
  provider, a model and an effort setting, such as one model at three effort settings.
- The manifest also describes how to reach each cloud provider and, where a key is needed, where
  it is kept (a reference, never the key itself). How it is reached is decided by D-013.
- Each local role may name its level. Overflow takes it to that level's cloud model, never a
  higher or a lower one; a role with no level never overflows. This replaces "the nearest level",
  which nothing defined, and "the most capable level is used only when asked for by name": a role
  that names the most capable level may overflow to it.
- Each level is also a role a client asks for directly, named `cloud-` and the level
  (`cloud-light`, `cloud-standard`, `cloud-deep`), and that level is used exactly. The middle
  level, `cloud` above, is renamed `cloud-standard` to match.
- **Considered: the manifest names each role's overflow target freely.** Lost because it lets a
  role overflow to a more capable and more costly level than the one it stands for.

**Overflow deferred, 2026-12-04:** overflow is a future feature (D-010), so a local role naming its
level is not built now. The levels, how providers are reached and the `cloud-<level>` roles are
built, second, after the local work.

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

**Amended, 2026-12-04:** the repository stands alone and refers only to public things. Its code,
its content and its commit messages may name public tools, projects and services, and never a
private repository, project, configuration or machine. The author and committer of a commit are
public by intent and are not part of the rule.

## D-008 MIT licence, held by the quartermaster authors

**Status:** Decided, 2026-12-04.

Anyone may use, change and redistribute the code, in any project, with the copyright notice kept.
The notice names "the quartermaster authors", not a person: who wrote what is in the git history,
and the repository names no one (D-007).

- **Considered: Apache 2.0.** Lost because its patent grant and notice rules add obligations a
  small tool does not need, and the aim is the least friction for anyone who wants to use it.
- **Considered: a copyleft licence (GPL, MPL).** Lost because it limits who can use the code,
  which is the opposite of the aim.

**Amended, 2026-12-04:** "the repository names no one" said more than D-007 does. What holds is
that no file in the repository names a person; the author of each commit is public by intent.

## D-009 The manifest is TOML

**Status:** Decided, 2026-12-04.

The manifest is one TOML file, read with a TOML library: the program's first dependency outside
Go's standard library.

- **Considered: JSON,** which Go reads with no dependency. Lost because the manifest is edited by
  hand and JSON allows no comments, so the reason for a weight or a level could not sit beside it.
- **Considered: YAML.** Lost because its indentation carries meaning and its parsers accept more
  forms than a short settings file needs, so a typing slip can change a value without an error.

## D-010 Local first, then cloud requests; overflow is a future feature

**Status:** Decided, 2026-12-04.

A request is served either locally or by a cloud model, and the client says which by the role it
asks for: a local role or a `cloud-<level>` role (D-005). Nothing moves a request from one to the
other.

- **Local first.** The point of the gateway is that free local models can work through a queue,
  overnight if need be, and a local request takes as long as it takes. Everything the local models
  need is built and working first.
- **Cloud requests second.** Requests for a cloud level, the levels and providers that serve them
  (D-005, D-013), the client's `cloud` permission, and the error a client gets when the provider
  fails (D-004) are part of the gateway, built after the local work.
- **Overflow is a future feature, not built now.** Moving a waiting local request to a cloud model
  (D-004, D-005), and the estimate of a wait it depends on, are neither built nor designed further
  until overflow is taken up. Until then nothing in a request can ask for it.
- There is no spending limit (D-004): the subscription's own limits reach the client as a
  provider failure.
- **Considered: a first version that serves local work only and refuses cloud requests.** Lost
  because cloud requests are part of the gateway; what is decided here is only the order they are
  built in.
- **Considered: overflow alongside cloud requests.** Lost because nothing needs it now, and its
  hardest part, estimating a wait, needs measurements the local work will produce.

## D-011 Built from this repository, run as a login agent, set up by the machine's own setup

**Status:** Decided, 2026-12-04.

- **Built from this repository alone.** Everything needed to build and install the gateway is
  here. Nothing about a particular machine is: its manifest, its client keys, the port the
  installed gateway answers on and the definition of the login agent belong to that machine's own
  setup, kept outside this repository, which places them and installs the gateway.
- **Installed, it runs as a login agent** of the user who owns the models: started at login, kept
  running in the background and restarted if it stops. After the machine restarts, it starts at
  the next login.
- **In development it runs through the checkout's up and down scripts,** on the development ports
  of that checkout. The installed gateway has a port of its own that no development run is
  given, so a test never collides with the gateway clients use.
- **Considered: a service started at boot.** Lost because it would run as its own account, which
  then needs its own sign-in to any cloud service. The machine is in use only by someone logged in,
  or able to log in remotely, and a login agent runs under that user's sign-ins already.

## D-012 A client key is random, shown once and kept only as a hash

**Status:** Decided, 2026-12-04.

- **Made by the gateway.** `quartermaster key new <client>` makes 32 random bytes and prints the
  key once, with the manifest line that holds its SHA-256. The gateway never writes the manifest,
  which belongs to the machine's own setup (D-011); the line is put there by whoever keeps that
  setup. The key itself goes to the client's own secret store and is never in the manifest.
- **Sent as a bearer token** in the `Authorization` header, where an OpenAI-style client already
  sends its API key, so a client changes only its address and its key.
- **Required on every request,** from this machine as from any other. The key is how the gateway
  knows whose share a request uses; a request without one is refused, never served as a default
  client.
- **The machine only, by default.** The gateway answers on the loopback address. Answering other
  machines is an explicit setting, meant for an encrypted private network, since a key travels in
  the clear otherwise.
- **A separate key for administration.** The pause switch and anything else that changes the
  gateway take their own key, so a client key cannot stop other clients' work.
- **Never logged.** The log names the client.
- **Considered: a slow, salted hash.** Lost because a 32-byte random key cannot be guessed, and a
  salt would turn the lookup made on every request into a comparison against every key.
- **Considered: no key for requests from the same machine.** Lost because the gateway could then
  not tell whose share a request uses.

## D-013 A cloud provider is a program, run once for each call

**Status:** Decided, 2026-12-04; built with the cloud requests, after the local work (D-010).

A cloud model is reached through the provider's own command-line program, already signed in on
the machine with the user's paid subscription. The gateway starts it once for each call, with no
tools and none of the machine's own settings, passes the level's model and effort, and reads its
answer as data.

- **Considered: the provider's API with a key.** Lost because it needs a new secret to keep, and
  is paid by the token rather than by the subscription the cloud models are meant to be used on.
- The gateway turns an OpenAI-style request into what the program takes, and its answer back.
- The text of a request goes to the program on its standard input, never as an argument other
  processes on the machine can see, and the program runs with its own record of conversations
  turned off, so no copy of the text is left on disk (the text is never logged).
- Checked before the cloud work starts: that the provider's terms allow its program, on a
  personal subscription, to be driven by a gateway serving other programs; that the program can
  take its input and keep no record as above; and whether its streamed output carries through as a
  streamed answer.

