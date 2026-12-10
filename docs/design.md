# Design

This is the design the decisions in `decisions.md` lead to. The local gateway is built, as
described under "What is built"; the cloud parts are not yet (D-010). The questions the design
leaves open are listed at the end.

## What it is

One program on the machine that runs the models. Clients send it ordinary OpenAI-style requests.
It decides when each request runs and which backend or provider serves it, and passes the answer
back, streaming included.

```
clients  ->  quartermaster  ->  local model server (several models, a few slots each)
                            ->  other local services (text recognition and the like)
                            ->  cloud models (only where the manifest allows)
```

A client changes two things to use it: the address it calls and the key it sends (D-012).

## Terms

| Term | Meaning |
|---|---|
| Client | A program that sends requests. It has a key, a weight and a list of roles it may use. |
| Role | A named capability a client asks for in the request's `model` field. |
| Backend | Something on the machine that can serve a role: a local model server or a local service. |
| Model | A loaded model on a backend, with the number of slots it has. |
| Slot | One request running on a backend's model. A model has a fixed number of slots. |
| Share | The fraction of slot time a client is owed when others are also waiting. |
| Grade | A local strength of work: a model and the settings it runs with (D-015). |
| Level | A grade of cloud capability: a provider, a model and an effort setting. |
| Provider | A cloud model service, described in the manifest by how it is reached. |

## The path of a request

1. **Identify.** The request's key names its client. A missing or unknown key is refused.
2. **Authorise.** The role must be one the client may use.
3. **Resolve.** The manifest maps the role to a model, directly or through a grade (D-015), and
   default settings, or, for a `cloud-<level>` role, to that level's provider, model and effort.
   Defaults fill in what the request left out; they never override what it set. A role's
   defaults apply over its grade's. A request is local or cloud by its role alone, and stays so
   (D-010).
4. **Wait or run.** If the model has a free slot, the request runs. Otherwise it waits. Whether a
   request for a cloud level waits at all is open (question 13).
5. **Cloud failing.** A request for a cloud level that the provider fails, its subscription's
   limits included, gets the provider's error. The gateway keeps no spending limit of its own
   (D-004). The client decides whether to send the request again to a local role.
6. **Record.** Client, role, backend or provider, wait, run time and token counts are written to
   the log. The text of requests and answers is never logged.

## The manifest

One TOML file (D-009) describes everything, along these lines. The cloud parts (providers, levels,
`cloud-<level>` roles and the `cloud` permission) are built after the local ones (D-010).

```toml
[backends.local]
kind = "openai"
url  = "http://127.0.0.1:1234/v1"

[providers.anthropic]          # how to reach a cloud provider (D-013): its signed-in program
program  = "claude"

# What each level means to the clients of this gateway. One model at three effort settings here;
# a level could as well name a different model or provider.
[levels.light]
provider = "anthropic"
model    = "claude-opus-5-5"
effort   = "medium"
[levels.standard]
provider = "anthropic"
model    = "claude-opus-5-5"
effort   = "high"
[levels.deep]
provider = "anthropic"
model    = "claude-opus-5-5"
effort   = "xhigh"

# Each loaded model: the backend that serves it, its id there and how many requests it runs at
# once. The slots belong to the model, so every grade and role on it shares them.
[models.big]
backend = "local"
id      = "big-model"
slots   = 4
[models.small]
backend = "local"
id      = "small-model"
slots   = 4
[models.embedder]
backend = "local"
id      = "embedding-model"
slots   = 2

# The local grades (D-015). Their names and how many there are belong to this manifest: here a
# small model, and a big one with its reasoning off and on. They are not the cloud levels above.
[grades.low]
model    = "small"
defaults = { reasoning_effort = "none" }
[grades.medium]
model    = "big"
defaults = { reasoning_effort = "none" }
[grades.high]
model    = "big"
defaults = { reasoning_effort = "high" }

[roles.general]
grade = "medium"

[roles.ocr]                    # names a model directly, with defaults of its own
model    = "big"
defaults = { temperature = 0, reasoning_effort = "none" }

[roles.fast]
grade = "low"

[roles.embed]
model = "embedder"

[admin]
key = "sha256:..."             # the administration key's hash, for the pause switch (D-012)

[clients.app-a]
key    = "sha256:..."            # the hash of the client's key (D-012); never the key itself
weight = 6
roles  = ["general", "ocr", "fast", "embed"]
cloud  = false                 # nothing from this client leaves the machine

[clients.app-b]
key    = "sha256:..."
weight = 3
roles  = ["general", "fast", "cloud-standard"]   # cloud-<level> asks for that level directly
cloud  = true

[clients.scripts]
key    = "sha256:..."
weight = 1
roles  = ["fast", "embed"]
```

Slots belong to the loaded model, not the role or the grade: `general`, `ocr` and the `medium`
and `high` grades above share the big model's four. A role names a grade or a model, never both,
and a client asks for a role, never for a grade (D-015): changing the model behind `medium`
moves `general` with it, and no client changes. Each level is also a role, named `cloud-` and
the level: `cloud-standard` above asks for the standard level directly, and a client may use it only if its `roles` list it and its `cloud`
allows it.

## Sharing slots

Each model keeps a count of slot time each client has used, scaled by the client's weight. When
a slot frees, it goes to the waiting client with the lowest scaled count.

- A client that was idle does not save up credit: on returning it starts level with the others.
- With weights 6, 3 and 1 and all three waiting, slot time divides 60%, 30% and 10%.
- If only the weight-1 client has work, it has every slot.
- A request may carry a lower weight for itself. It may not carry a higher one.

A pause switch stops new work starting on local backends, for times the machine is needed for
something else. Waiting requests stay queued; running ones finish.

## What is built

The local gateway: everything above except three things. The cloud parts are not built, and a
manifest that names them is refused until they are. A request cannot yet lower its own weight
(question 9): every request runs at its client's weight. Non-model backends (question 6) are not
built: a backend is an OpenAI-style model server. The choices below that D-016 does not record
are recorded in D-017.

| Route | Key | What it does |
|---|---|---|
| `POST /v1/...` | a client's | The path of a request above. The path and query pass to the backend unchanged. |
| `GET /v1/models` | a client's | The roles that client may use, as an OpenAI-style list of models. |
| `GET /healthz` | none | Says the gateway is up, so a start script can wait for it. |
| `POST /admin/pause`, `POST /admin/resume` | the administration key | The pause switch, then the status. |
| `GET /admin/status` | the administration key | Whether it is paused; each model's slots, running count and waiting clients. |

- **Refusals** use the shape an OpenAI-style client already reads, `{"error": {"message",
  "type", "code"}}`, with codes `missing_key` and `unknown_key` (401), `role_not_allowed` (403,
  the same for a role that does not exist), `bad_request` (400), `request_too_large` (413, over
  64 MiB), `queue_full` (429, the client's waiting limit reached, D-018), `stopping` (503, the
  gateway is stopping, D-018), `backend_unreachable` (502) and `not_admin` (401 on the
  administration routes). `queue_full` and `stopping` carry `Retry-After: 10`. The live view
  refuses a key that is not the viewer or administration key with `not_viewer` (401).
- **What the backend gets:** the request with the role replaced by the model's id at the backend,
  the defaults only where the request left a field out, and every other field's value as it was
  sent. The JSON around the values is written again: fields in name order, the whitespace
  between a value's parts removed, and a field named twice kept once, with its last value. The
  path is as the client escaped it, and the client's headers pass without its key (in
  `Authorization` or `X-Api-Key`), its cookies, or those that describe only its connection.
- **What the client gets:** the backend's answer as it was sent, status, headers and body, the
  backend's own `model` field and redirects included. An answer the backend breaks off part way
  reaches the client broken, never as an answer that looks whole.
- **The log** is one JSON line for each request, on standard output, or with `-log FILE` in that
  file, kept under a ceiling of 40 MiB by default (D-019): `outcome` (`served`,
  `refused`, `gave_up_waiting`, `client_left`, `stopped_waiting`, `cut_off_by_stop`,
  `backend_unreachable` or `backend_broke_off`),
  `status`, `reason`, `path`, `client`, `role`, `backend`, `model`, `wait_ms`, `run_ms`, and
  `prompt_tokens` and `completion_tokens` when the answer reported them (D-016). `reason` is the
  error code the client was sent when the gateway refused or failed the request itself
  (`missing_key`, `unknown_key`, `role_not_allowed`, `bad_request`, `request_too_large`,
  `queue_full`, `stopping`, `backend_unreachable`, `internal_error`), and empty otherwise (D-022).
  The list of models is logged too, served or refused. The role and
  the path are written only once the client is known to be allowed the role, so the log holds
  nothing a caller typed freely: a refused request is logged with neither. An authorised
  client's path is logged. There is no field for text.
- **The manifest** is read once, at start. A setting the reader does not know is an error, and
  so is a default that cannot be sent as JSON (TOML allows `nan` and `inf`) and two backends at
  one address.
- **Waiting** is limited for each client by the bytes it holds waiting, `waiting_mb` in its
  manifest entry, 256 by default, claimed before a request's body is read (D-018). Waiting
  requests are held in memory only.
- **Stopping** refuses every waiting request at once with `stopping`, and every later one, and
  gives running ones 20 seconds to finish. Those still running then are cut off, and the
  process waits up to 2 seconds more for their log lines before it exits (D-018).
- **The live view** (D-023) is served only with `serve -ui HOST:PORT`, on that address alone, which
  never answers the model API:

| Route | Key | What it does |
|---|---|---|
| `GET /`, `GET /assets/...` | none | The page, embedded in the binary. It holds nothing secret. |
| `GET /api/events` | the viewer or administration key | Server-sent events: a `snapshot`, then `wait`, `run`, `done` and `paused` as they happen and a `tick` each second. |
| `POST /api/pause`, `POST /api/resume` | the administration key | The pause switch, as on the gateway's own address. |

  A request's events carry the fields of its log line and an id that links them; a refused request
  has no id and only a `done`. The last 500 finished requests are kept in memory for a page that
  opens. A browser more than 256 events behind is dropped and reconnects to a fresh snapshot; a
  stop ends every stream. The page allows no script, style or connection from any other origin.

## What it does not do

- It does not read requests to decide what they are (D-001).
- It does not run multi-step agents (D-005).
- It does not load or unload models. The model server and the machine's own setup do that.
- It does not listen beyond the machine unless configured to.
- It does not move a request between the machine and the cloud. Overflow, a waiting local request
  moving to a cloud model when the machine is busy, is a future feature (D-010); its intended
  shape is recorded in D-004 and D-005.

## Open questions

1. **The manifest format:** answered: TOML (D-009).
2. **Client keys:** answered: D-012.
3. **Estimating a wait:** overflow needs a guess at how long a request will wait. The simplest
   rule is "no free slot after N seconds"; a better one needs measurements first. Future, with
   overflow (D-010).
4. **The spending limit:** answered: there is none (D-004). The subscription's own limits apply
   and reach the client as a provider failure.
5. **Reaching the cloud models:** answered: the provider's signed-in command-line program, run
   for each call (D-013).
6. **Non-model backends:** the request and answer shape for a service such as text recognition.
7. **The licence** for this repository. Answered: PolyForm Noncommercial or PolyForm Small
   Business, at the user's choice (D-021; D-008, MIT, before it).
8. **How it is started and stopped** on the machine: answered in D-011. What the up and down
   scripts need is settled when there is a program to start.
9. **How a request lowers its own weight** (D-003): where in the request the lower weight is
   carried, and what happens to a value that is not lower than the client's own.
10. **How a request asks to overflow** (D-004): where in the request it is carried. Like the
   weight, it is something the client states; the gateway never works it out from the text.
   Future, with overflow (D-010).
11. **The error when the provider fails:** its status code and body, so a client can tell it from
   other refusals and choose to send the request again locally. Settled before the cloud work.
12. **When the provider fails:** answered in D-004: a request for a cloud level gets the error.
13. **Shares in the cloud:** whether a request for a cloud level waits its turn by weighted share,
   or in any queue at all. Sharing slots above is written for local slots only. Settled before the
   cloud work.
14. **How quality is scored** (D-014). Proposed, not agreed: each grade has a set of cases for the
   kind of work it is meant for, and a pass mark for each set. A case holds its input, what a right
   answer is (exact fields, labels or a written rubric) and the failure it guards against. Scoring
   is by code first (exact or normalised match, figures within a tolerance, a schema, a label),
   against a checked reference answer second, and by a cloud level judging a rubric last, that
   judge first checked against cases graded by hand. Each case runs several times, since a local
   model is not repeatable when several slots run at once, and the report gives the pass rate with
   the time and tokens each grade took. A run against a model expected to fail, and one with
   answers spoilt on purpose, shows the scoring can fail.
