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

**Superseded, 2026-12-10,** by D-021: the licence is now PolyForm Noncommercial or PolyForm Small
Business, at the user's choice. What D-008 released under MIT stays under it.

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


## D-014 Quality is measured by a program in this repository that is a client of the gateway

**Status:** Decided, 2026-12-05.

Whether a model gives answers of the quality its role or grade (D-015) is meant for is measured by
an evaluation program kept in this repository. It sends a fixed set of cases to the gateway as an
ordinary client, with its own key and weight, and scores the answers that come back.

- **A client, never part of the gateway.** Scoring an answer means reading it, which the gateway
  never does (D-001). As a client, the program also tests the whole path a real request takes,
  the role's and grade's defaults included.
- **Tested with invented content only.** The repository holds the program and example cases made
  up for it (D-007). A real set of cases, built from a setup's own work, and the reports of its
  runs belong to that setup, outside this repository, like its manifest (D-011).
- How the cases are scored is open (design, question 14).
- **Considered: a separate tool outside this repository.** Lost because the program and the
  manifest shape it reads change together, and keeping them in one place lets each change be
  tested against the other.

## D-015 Local grades, defined in the manifest

**Status:** Decided, 2026-12-05.

A setup may run several local models of different strength, and one model at different settings
(its reasoning on or off) is a different grade of work again. The manifest names these as local
grades: each grade is a loaded model and the settings it runs with. Every grade is defined in the
manifest; their names and how many there are belong to its owner, and the gateway assumes none.

- **A role names a grade or a model, never both.** A role that names a grade moves to a new model
  when the grade's line changes, so changing the model behind a strength of work is one edit.
  Defaults apply in order: the grade's, then the role's over them, then what the request set over
  both.
- **Clients still ask for roles** (D-002). There is no role that asks for a local grade directly,
  since a client asking for a strength, not a task, could not later be moved to a model or service
  suited to its task without changing it.
- **Local grades are not cloud levels.** The cloud levels (D-005) are far stronger than the local
  models a setup is expected to run, so a name shared by a grade and a level would mean two
  different things. The two are separate ladders and are never compared by name. Overflow, when it
  is built (D-010), still takes a local role to the cloud level that role names.
- **Slots are declared on the model.** Roles and grades now reach a model without naming it, so
  the model's slots are written once, on the model, and no longer on a role. Every model states
  its slots: a model without them is a manifest error, not one request at a time, since the
  number is what the model's entry is for and a guess would leave it running with a value nobody
  chose.
- **Considered: one scale shared by local grades and cloud levels.** Lost because the cloud levels
  are far stronger, so the same name would promise the same quality and not deliver it.
- **Considered: no grades, each role naming its model.** Lost because with several local models of
  different strength, moving every role of one strength to a new model means editing each role.

## D-016 Choices made while building the local gateway

**Status:** Decided, 2026-12-05, for the items below. Other choices made while building are
added here as they are agreed.

- **The address is always given.** `serve` takes `-listen` with no default. The installed
  gateway's port belongs to the machine's own setup (D-011), and a development run is given its
  checkout's port, so a default would be a port no run should take by accident. The address must
  name its host: one with no host answers on every network the machine has, which D-012 allows
  only on purpose, so `-listen :PORT` is refused and the machine-only form is `127.0.0.1:PORT`.
- **A streamed answer is logged without token counts unless the client asked for them.** The
  model server reports counts in a stream only when the request asks (`stream_options` with
  `include_usage`). Adding that to a request would add a chunk to the answer the client gets,
  which some OpenAI-style clients do not expect. Shares are counted in slot time (D-003), so the
  counts are a record, not something the gateway decides with.
- **Considered: a default address on the machine's loopback.** Lost because the only port worth
  defaulting to is the installed gateway's, which development runs must never take.
- **Considered: asking for counts on every streamed request.** Lost because it changes the answer
  the client gets, which a gateway that only passes answers through must not do.

## D-017 The rest of the local gateway's surface

**Status:** Decided, 2026-12-05. Made while building and proposed; then decided on the evidence
of the tests that hold each item.

- **A setting the manifest reader does not know is an error,** never skipped. The manifest is
  edited by hand and decides who may use what, so a misspelt setting silently ignored would leave
  the gateway running with a value nobody chose.
- **The manifest is read once, at start.** A change takes a restart. Reading it again while
  running would need a rule for requests already waiting under the old one, and nothing needs it
  yet.
- **Refusals use the OpenAI-style error shape** with a code for each kind: `missing_key`,
  `unknown_key`, `role_not_allowed`, `bad_request`, `request_too_large`, `backend_unreachable`
  and `not_admin`. A client already reads that shape, and the code lets it tell the refusals
  apart.
- **A role that does not exist is refused like one the client may not use,** so a client cannot
  find out which roles exist beyond its own.
- **`GET /healthz` needs no key,** so a start script can wait for the gateway without holding
  one. It says only that the gateway is up.
- **Administration is `POST /admin/pause`, `POST /admin/resume` and `GET /admin/status`,** each
  needing the administration key (D-012), each answering with the state after it.
- **The role and the path are logged only once the client is known to be allowed the role,** so
  the log never holds text a caller typed freely, from anyone who can reach the port. An
  authorised client's path is logged, since it says which kind of call was made.
- **A default that cannot be sent as JSON refuses the manifest,** as does a second backend at an
  address another already has. Each would otherwise leave the gateway running other than the
  manifest says: a setting dropped from every request, or one model with two sets of slots.
- **The answer passes through as the backend sent it,** its own `model` field and any redirect
  included, and one the backend breaks off reaches the client broken. Roles are how a client
  asks, not a secret: rewriting the model field would mean reading and changing every answer and
  every streamed piece, which D-016's reasoning rules out.
- **The largest request is 64 MiB.** Requests carry images as text, so the limit is generous; it
  exists so one request cannot take the machine's memory.
- **Stopping gives running requests 20 seconds to finish,** then ends them, since the process is
  going away.

## D-018 A limit on what a client holds waiting, and a stop that ends waiting at once

**Status:** Decided, 2026-12-05, by experiment: the real gateway in front of a backend that held
every request, flooded and stopped, its memory and its clients' answers measured.

**What was measured, before the change:**

- A waiting request cost the gateway about three times its size in memory at its peak: nine
  50 MB requests waiting raised it to 1.6 GB, and nothing limited how many could wait.
- A stop while paused took the full 20 seconds whenever anything waited, and every waiting
  client got a dropped connection with no answer, logged as if it had given up. Not paused, the
  waiting ones met the same end after 20 seconds.

**Decided:**

- **Each client may hold only so many request bytes waiting,** `waiting_mb` in its manifest
  entry, 256 by default, from 1 to 1048576. A request that would take it over is refused with
  429 and the code `queue_full`. A client with nothing
  waiting is always admitted, so one request of any accepted size can wait its turn.
- **The room is claimed before the body is read,** from the length the request declares; a body
  of no declared length is given the room left and counted at its real size once read. A refused
  body is read to nothing, so the client hears the 429. Measured after: twenty 50 MB requests
  from one client held the gateway to 0.73 GB (2.9 GB when the limit was checked after reading),
  and a batch of two hundred 1.5 MB images to 0.69 GB, 171 waiting and 29 told to send again.
  Two thousand 4 KB text requests waiting cost 90 MB, well inside the default.
- **A stop ends every waiting request at once** with 503 and the code `stopping`, and refuses
  every later one, so their clients send them again rather than wait for an answer that cannot
  come. Running requests keep their 20 seconds. Measured after: a stop while paused with five
  waiting ends at once, each client answered 503. The log tells the cases apart:
  `stopped_waiting`; `cut_off_by_stop` for a running request whose connection was closed when
  the 20 seconds ran out; `client_left` for one whose client left before that. The process
  waits up to 2 seconds after closing the connections, so each cut-off request writes its line
  before it exits: without the wait the real binary wrote none.
- **Both refusals carry `Retry-After: 10`.** The OpenAI clients for Python and Node retry a 429
  and any status from 500 up, twice by default, at about half a second and then one second;
  they wait for a `Retry-After` instead when one is given, up to 60 seconds for Node and 120 for
  Python. Without the header a client gives up after about a second and a half, less than a
  full queue or a restart takes; with it, after about 20 seconds. That a restart under the
  machine's supervisor fits in that time is not yet measured: it is checked when the gateway is
  installed (D-011).

- **Considered: no limit.** Lost because the measured cost grows without bound with the queue,
  on a machine whose memory the models need.
- **Considered: one limit for the whole gateway.** Lost because one client's flood would then
  refuse every other client's work, the lockout weighted shares exist to rule out (D-003).
- **Considered: a limit on the number of requests.** Lost because the cost is in bytes: a count
  that held a batch of images in check would refuse thousands of small text requests that cost
  little.
- **Considered: keeping waiting requests on disk.** Lost because request text is written nowhere
  (the log holds none, D-013 keeps none for the cloud), and a queue on disk would be a copy of it.
- **Considered: letting waiting requests wait out the stop.** Lost because nothing new starts
  during a stop, so they could only be dropped at its end, with no answer to tell a stop from a
  failure.

## D-019 The request log keeps itself under a ceiling

**Status:** Decided, 2026-12-07.

An installed gateway runs for months, and its log, one line for each request, would otherwise grow
for as long as it runs. Lines measured about 190 bytes each.

- **`serve -log FILE` writes the log to that file and keeps it under a ceiling.** When the file
  would pass its size, `-log-mb`, 10 MiB unless given, it is moved aside as `FILE.1`, older files
  move up a place, and the oldest past `-log-keep`, 3 unless given, is given up. The log never
  takes more than the size times one more than the number kept: 40 MiB by default, some two
  hundred thousand requests. With no `-log` it goes to standard output, as before, and whatever
  runs a development gateway keeps it as it likes.
- **The oldest lines are the ones given up, and nothing is kept apart.** Nothing in the log is the
  only record of something that matters: every refusal and failure is also answered to the
  client that met it, and shares are decided from the scheduler's own state, never from the log.
  A record kept longer than the ceiling allows is a client's to keep.
- **A line is never split.** Each line goes whole into one file, so every file holds only whole
  JSON lines. A line longer than the size on its own gets a file of its own.
- **A move that fails loses no line.** The lines go on into the file already open and the move is
  tried again at the next line: a problem moving files costs the ceiling for a while, never a
  record.
- **A log that cannot be opened stops the start,** before the address is taken, like a manifest
  with problems: a gateway that could not record its requests is not run.
- **Started again, it adds to the file there** and counts what it holds, so the ceiling holds
  across restarts and the lines just before one are kept.
- **A file deleted or moved away while the gateway runs is started again** at the next line, at
  the path, and the kept files stay as they were: the lines stay where they can be read, and a
  missing file is nothing to move.
- **A move that cannot make its new file moves nothing.** The new file is made first, under a
  temporary name, so running out of file descriptors at that moment leaves every kept file where
  it was and the move is tried again at the next line.
- **The file is readable by its owner alone,** a file already there included, so a file the
  gateway's account cannot make its own stops the start. It names clients and roles and when they
  used the models. Anything but a regular file (`/dev/null`, a pipe) is refused before its mode is
  touched: it can be kept under no ceiling, and an administrator's account changing a device's
  mode would break the device for every other account.
- **The file belongs to one gateway.** Two on one path would each keep their own count. Opening
  it removes any new file a stopped move left under its temporary name.
- **The size is at most 1024 MiB,** far past any use, and a size or count given with no file is
  refused, since it says a file was expected.
- **Considered: the system's own log rotation.** Lost because on a machine where the gateway runs
  as a login agent it needs the administrator's rights to set up, and a process writing to a file
  the rotation moves keeps writing to the moved file unless it is told to open the file again,
  which would be a signal to handle for the same result.
- **Considered: a rotation package from elsewhere.** Lost because the whole of it is some sixty
  lines here, and the gateway has one outside dependency, the manifest's reader.
- **Considered: rotating by day.** Lost because the ceiling is what matters: a busy day would still
  grow without limit.

## D-020 check -json says what a manifest defines, for a machine's setup to compare

**Status:** Decided, 2026-12-07.

A machine's own setup keeps records the manifest has to agree with: the models its model server
loads and how many requests each runs at once, the port it serves on, the keys it holds. To check
them it has to read the manifest.

- **`quartermaster check -manifest FILE -json` writes what the manifest defines as one JSON
  object:** each backend's kind and address, each model's backend, id and slots, each role
  resolved to its model (and its grade, where it has one), each client's weight, roles, waiting
  limit in MiB and key hash, and the administration key's hash. It reads the manifest as the
  gateway does and says nothing for a manifest with problems, which it refuses as `check` does.
- **The hashes are in it** because they are no secret (D-012), and they are what lets a setup
  check that the key it holds is the one the manifest names.
- **Considered: each setup reading the TOML itself.** Lost because a second reader could read the
  file otherwise than the gateway does (a default filled in, a role resolved), and the setup would
  then check its records against a manifest the gateway does not serve.

## D-021 Free for the small, paid for by the large: PolyForm Noncommercial or Small Business

**Status:** Decided, 2026-12-10. Supersedes D-008 for every version after commit 809c52c.

The software is free for people and organisations that cannot be expected to pay, and asks
those that can to pay. From the next commit it is offered under either of two licences, at the
user's choice, with the official texts kept unchanged in `LICENSES/`:

- **PolyForm Noncommercial 1.0.0:** personal use with no commercial application, and use by
  charities, schools, public research, public safety and health, environmental and government
  organisations.
- **PolyForm Small Business 1.0.0:** use for a company with fewer than 100 people and less than
  1,000,000 USD (2019, adjusted for inflation) of revenue in the prior tax year.

Any other use needs a commercial licence from the licensor, asked for through an issue. The
versions released under MIT, up to and including 809c52c, stay available under MIT: a licence
already granted cannot be taken back, and nothing here tries to.

- **Considered: PolyForm Small Business alone.** Lost because its text names only small
  businesses as a permitted purpose: a person using it at home, or a charity or school of any
  size, would have no licence, which is the opposite of being free where people cannot afford it.
- **Considered: staying MIT and asking for donations.** Lost because it gives a large company no
  reason to pay.
- **Considered: AGPL with a commercial licence.** Lost because it lets a large company use the
  software free as long as it publishes its changes, which a company running it inside its own
  network never has to do.
- **Considered: Business Source License.** Lost because each version turns into an open source
  licence after a few years, and its permitted use has to be written as a custom grant, where
  the PolyForm texts are standard and already reviewed.

It is no longer an open source licence in the Open Source Initiative's sense; the repository
calls it source available.

## D-022 The log says why a request was refused, and records the list of models

**Status:** Decided, 2026-12-10.

Two gaps in the request log left questions it should answer. A refusal was logged as `refused`
with its status alone, so a 401 could not say whether the client sent no key or a key the gateway
does not know: two different faults, put right in different places. And a served list of models
wrote no line at all, so a client that asked for the list on starting left no sign that it was set
up and could reach the gateway.

- **Each request's line has a `reason`:** the error code the client was sent whenever the gateway
  refused or failed the request itself, and empty when it was passed to the backend. It is one of
  the gateway's own fixed codes, never text the caller chose, so it is logged before the client is
  known as well as after, unlike the path and the role.
- **A list of models is logged whether it is served or refused,** with the client and the path when
  served, as a request for a model is. It is counted among the requests being handled, so its line
  is written before the process exits.
- **Considered: logging only refused listings, as before.** Lost because the served listing is the
  one that shows a client is set up; the refused one shows only that something knocked.
- **Considered: a separate field for each kind of fault.** Lost because the client already gets one
  code naming its refusal, and the log saying the same code is what lets the two be matched.

## D-023 A live view of the gateway, on an address of its own

**Status:** Decided, 2026-12-10.

The log says what happened, a line at a time. A person running the gateway also wants to see what
is happening: who is talking to it, what is waiting and running on each model, how long things
take, and whether the shares are working. They want it from the machine itself and from their
other machines on a private network.

- **A second, optional listener, `serve -ui HOST:PORT`, answers the live view and nothing else.**
  The model API is never reachable through it, so the view can be opened to other machines while
  the model API stays on the machine. It is held to the same address rules as `-listen` (D-016).
  Reaching it from other machines over HTTPS is the machine's own setup, such as a private
  network's own serving of a local port, not the gateway's.
- **A viewer key, `[viewer]` in the manifest,** may watch and do nothing else. The administration
  key may watch too, and is the only key that can turn the pause switch from the view. A client's
  key cannot watch: a client may use the gateway, not see every other client use it.
- **What it shows is what the log holds,** live: each request as it starts to wait, starts to run
  and finishes, with the fields of its log line; never request or answer text.
- **One stream, `GET /api/events`, as server-sent events,** opening with a snapshot (the models,
  the clients, what is waiting and running, and the last 500 finished requests) and then each
  change, with a tick each second for the clock and the bytes each client has waiting. The
  snapshot and the changes after it are taken under one lock, so nothing is missed or seen twice.
- **A browser can never hold up a request.** Each one may fall 256 events behind; past that it is
  dropped, and it reconnects to a fresh snapshot. A stop ends every stream, so the browsers
  watching cannot hold the stop open, and the view's listener has one second to close.
- **The page is TypeScript built with the toolchain floor** (Vite, TypeScript 7, oxlint), in
  `ui/`. It is built into `internal/webui/dist` and embedded in the binary, and the build is
  committed, so `go install` builds a gateway with its page from source with no Node on the
  machine. The gate rebuilds it and fails when the committed build is not the build of the
  source. The page loads nothing from anywhere else: its own files, the machine's own fonts, and
  a policy that allows no other origin.
- **The key is sent in the Authorization header** from a fetch, not in the address an
  EventSource would need, where it would be kept in history and in any log on the way. The
  browser keeps it in local storage until the person signs out.
- **Considered: plain JavaScript with no build.** Lost because the toolchain floor holds for
  every TypeScript or JavaScript project, and the cost it saves, a second build in a Go
  repository, is paid once by committing the build.
- **Considered: serving the view on the gateway's own address.** Lost because opening the view to
  other machines would then open the model API to them too.
- **Considered: polling a status route instead of a stream.** Lost because requests that start
  and finish between two polls would never be seen, and the live slots would move in jumps.

## D-024 A help site on GitHub Pages, in plain HTML

**Status:** Decided, 2026-12-10.

Someone who hears of the gateway needs to learn what it does and how to start, without reading
the design. The site in `site/` explains it: the problem, the path of a request, shares, roles
and grades, keys, the live view, getting started and the licence. It describes only what is
built, and calls what is planned planned.

- **Plain HTML and CSS, no script and no build,** published from `site/` to GitHub Pages by
  `.github/workflows/pages.yml` when main changes it. The gate checks its format with prettier.
  It loads nothing from anywhere else.
- **Considered: a static site generator.** Lost because one page needs no templates, and a
  generator is a second toolchain to keep at the floor.
- **Considered: the README alone.** Lost because the README is for someone working on the code;
  the site is for someone deciding whether to use it.

## D-025 main changes only through pull requests that pass the gate

**Status:** Decided, 2026-12-10.

With the gateway, its licence, its live view and its site published, main is protected: every
change reaches it through a pull request whose `verify` check passed, merged with a merge commit.
Nobody pushes to main directly, the administrator included, and main cannot be force-pushed or
deleted. No approving review is required, because one person maintains it; the check is the
gate.

## D-026 Releases are version tags on main, starting at v0.1.0

**Status:** Decided, 2026-12-11.

A release is an annotated tag `vMAJOR.MINOR.PATCH` on a merge commit of main, with its notes on
the repository's releases page. The first is v0.1.0: the local gateway as D-016 to D-025 describe
it. `go install .../cmd/quartermaster@latest` then installs the newest release rather than
whatever main holds, and the live view names the release an installed build came from.

The major version stays 0 while the manifest format and the routes may still change, which the
cloud roles (D-010) are likely to do. A change that makes a working manifest or client fail
raises the minor version and says so in the release notes.

- **Considered: no releases, main is the release.** Lost because `@latest` then follows every
  merge, and nobody can name the build they run or go back to it.
- **Considered: starting at v1.0.0.** Lost because a 1 promises a manifest and routes that do not
  change, before the cloud roles have shaped them.

## D-027 A release is published by a workflow when its tag is pushed

**Status:** Decided, 2026-12-11.

Pushing a version tag is the release. The release workflow (`.github/workflows/release.yml`)
refuses a tag that is not a version, is not on main, or has no notes in `CHANGELOG.md`; then it
runs the gate, builds the program for macOS and Linux on arm64 and amd64, checks that the build
names itself as the release, writes `SHA256SUMS`, records a build provenance attestation for each
archive, and publishes the release as a draft that is made public once every file is attached.

- **Notes come from `CHANGELOG.md`.** A pull request that changes what the program does adds a
  line under `## Unreleased`; a release is a pull request that moves them under the version's
  heading, then the tag. `scripts/release-notes.sh` takes the section out, and fails when there is
  none, so a tag pushed early publishes nothing.
- **Releases cannot change once published.** Version tags are protected by a ruleset: they cannot
  be moved or deleted. The repository's immutable releases setting keeps a published release's
  files as they were published.
- **A build says which it is.** `quartermaster version` and the live view name a release by its
  version, including a build of a clean checkout at its tag, which also knows its commit; any other
  build is named by its commit.
- **The real gateway runs releases; development runs checkouts.** A machine that serves clients
  installs a release; a checkout under development runs its own build on its own ports (D-011).

- **Considered: a release tool such as GoReleaser.** Lost because four builds, an archive each and
  a checksum file are a dozen lines of shell, which the gate can read and no tool's configuration
  has to be learned for.
- **Considered: keeping releases by hand.** Lost because nothing then checks that the tag is on
  main and passes the gate, the notes are written twice, and there are no programs to download.
- **Considered: signing with a key I keep.** Lost because the attestation is signed through the
  workflow's own identity, with no key to keep or lose, and anyone can check it with
  `gh attestation verify`.
