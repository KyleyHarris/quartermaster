# Design

Nothing here is built. This is the design the decisions in `decisions.md` lead to. The questions
it leaves open are listed at the end.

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
| Slot | One request running on a backend's model. A model has a fixed number of slots. |
| Share | The fraction of slot time a client is owed when others are also waiting. |
| Level | A grade of cloud capability: a provider, a model and an effort setting. |
| Provider | A cloud model service, described in the manifest by how it is reached. |

## The path of a request

1. **Identify.** The request's key names its client. A missing or unknown key is refused.
2. **Authorise.** The role must be one the client may use.
3. **Resolve.** The manifest maps the role to a backend, a model and default settings, or, for a
   `cloud-<level>` role, to that level's provider, model and effort. Defaults fill in what the
   request left out; they never override what it set. A request is local or cloud by its role
   alone, and stays so (D-010).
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

[roles.general]
backend = "local"
model   = "big-model"
slots   = 4

[roles.ocr]                    # a second role on the same loaded model, with its own defaults
backend = "local"
model   = "big-model"
defaults = { temperature = 0, reasoning = "none" }

[roles.fast]
backend = "local"
model   = "small-model"
slots   = 4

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

Slots belong to the loaded model, not the role: `general` and `ocr` above share the same four.
Each level is also a role, named `cloud-` and the level: `cloud-standard` above asks for the
standard level directly, and a client may use it only if its `roles` list it and its `cloud`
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
7. **The licence** for this repository. Answered: MIT (D-008).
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
