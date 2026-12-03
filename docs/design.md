# Design (draft for review)

Nothing here is built. This is the design the decisions in `decisions.md` lead to, written down
so it can be corrected before any code exists. Each open question is listed at the end.

## What it is

One program on the machine that runs the models. Clients send it ordinary OpenAI-style requests.
It decides when each request runs and which backend serves it, and passes the answer back,
streaming included.

```
clients  ->  quartermaster  ->  local model server (several models, a few slots each)
                            ->  other local services (text recognition and the like)
                            ->  cloud models (only where the manifest allows)
```

A client changes one thing to use it: the address it calls.

## Terms

| Term | Meaning |
|---|---|
| Client | A program that sends requests. It has a key, a weight and a list of roles it may use. |
| Role | A named capability a client asks for in the request's `model` field. |
| Backend | Something that can serve a role: a local model server, a local service, a cloud API. |
| Slot | One request running on a backend's model. A model has a fixed number of slots. |
| Share | The fraction of slot time a client is owed when others are also waiting. |

## The path of a request

1. **Identify.** The request's key names its client. An unknown key is refused.
2. **Authorise.** The role must be one the client may use.
3. **Resolve.** The manifest maps the role to a backend, a model and default settings. Defaults
   fill in what the request left out; they never override what it set.
4. **Wait or run.** If the model has a free slot, the request runs. Otherwise it waits.
5. **Overflow, if allowed.** A waiting request whose client may use a cloud backend, and which
   has not marked itself private, moves to the cloud role for its level once its expected wait
   passes the limit, as long as the spending limit has room.
6. **Record.** Client, role, backend, wait, run time and token counts are written to the log.
   The text of requests and answers is never logged.

## The manifest

One file describes everything. The format is open; the content would be along these lines.

```toml
[limits]
overflow_after = "5s"          # a cloud-allowed request waits no longer than this locally
cloud_spend_per_day = 2.00     # in the account's currency; 0 turns cloud use off

[backends.local]
kind = "openai"
url  = "http://127.0.0.1:1234/v1"

[backends.cloud]
kind = "cloud"
key_from = "keychain:quartermaster-cloud"   # a reference; a key is never written in this file

[roles.general]
backend = "local"
model   = "big-model"
slots   = 4

[roles.ocr]                    # a second role on the same loaded model, with its own defaults
backend = "local"
model   = "big-model"
defaults = { temperature = 0, reasoning = "none" }
overflow = "cloud"

[roles.fast]
backend = "local"
model   = "small-model"
slots   = 4
overflow = "cloud-light"

[roles.cloud-light]
backend = "cloud"
model   = "smallest"
[roles.cloud]
backend = "cloud"
model   = "middle"
[roles.cloud-deep]             # never an overflow target; used only when asked for by name
backend = "cloud"
model   = "largest"
effort  = "medium"

[clients.app-a]
weight = 6
roles  = ["general", "ocr", "fast", "embed"]
cloud  = false                 # nothing from this client leaves the machine

[clients.app-b]
weight = 3
roles  = ["general", "fast", "cloud"]
cloud  = true

[clients.scripts]
weight = 1
roles  = ["fast", "embed"]
```

Slots belong to the loaded model, not the role: `general` and `ocr` above share the same four.

## Sharing slots

Each model keeps a count of slot time each client has used, scaled by the client's weight. When
a slot frees, it goes to the waiting client with the lowest scaled count.

- A client that was idle does not save up credit: on returning it starts level with the others.
- With weights 6, 3 and 1 and all three waiting, slot time divides 60%, 30% and 10%.
- If only the weight-1 client has work, it has every slot.
- A request may carry a lower weight for itself. It may not carry a higher one.

A pause switch stops new work starting on local backends, for times the machine is needed for
something else. Waiting requests stay queued; running ones finish.

## What it does not do

- It does not read requests to decide what they are (D-001).
- It does not run multi-step agents (D-005).
- It does not load or unload models. The model server and the machine's own setup do that.
- It does not listen beyond the machine unless configured to.

## Open questions

1. **The manifest format:** TOML as above, or another.
2. **Client keys:** where each client's key is kept, and whether a key is needed at all for
   requests from the same machine.
3. **Estimating a wait:** overflow needs a guess at how long a request will wait. The simplest
   rule is "no free slot after N seconds"; a better one needs measurements first.
4. **The spending limit:** counted from the token counts each answer reports and a price table in
   the manifest, or read from the provider.
5. **Reaching the cloud models:** through the provider's API with a key, or through an installed
   command-line client. To be checked against the provider's current documentation.
6. **Non-model backends:** the request and answer shape for a service such as text recognition.
7. **The licence** for this repository. Answered: MIT (D-008).
8. **How it is started and stopped** on the machine, and what its up and down scripts need.
