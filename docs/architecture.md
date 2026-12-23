# Architecture

Vocero is one process with one database file. There is no queue server, no cache and no scheduler next to it, because SQLite and a few goroutines do that work.

```mermaid
flowchart LR
  subgraph who [Who asks]
    agent[Claude Code, Codex, Cursor]
    cli[vocero command]
    code[Your code]
    web[Web app]
  end
  subgraph one [One program]
    ops[Operations<br>REST, MCP, OpenAPI]
    core[Core<br>posts, inbox, automations, stats]
    run[Worker]
    ad[14 adapters]
    db[(SQLite file)]
  end
  nets[Networks]
  agent -- MCP --> ops
  cli --> ops
  code -- REST --> ops
  web --> ops
  ops --> core
  core <--> db
  run <--> db
  core -- wakes --> run
  run --> ad
  ad <--> nets
  nets -- webhooks --> ops
```

## One list of operations

`internal/api/ops.go` names each operation once, with its Go input and output types. REST routes, the OpenAPI description, the MCP tools, `/llms.txt`, the command line and the types of the web app all come from it. If something works in the app, an agent can do it too.

Over MCP, agents get the 13 tools they use all the time, plus `search_operations` and `call_operation` for the rest. That keeps the tool list short, which saves their context.

## The worker sleeps

`App.Run` asks each kind of work (posts, webhooks, automations, inboxes, metrics, tokens, feeds, cleaning) what is due and when it wants to be asked again. Then it sleeps until the earliest of those times, or until something changes. Nothing polls the database, so an idle Vocero uses no processor time.

Work runs in small lanes: four posts, four webhooks, two background jobs and one picture at a time. One account never publishes two posts at once.

## The life of a post

A **post** is what you wrote. It has one **target** per account, with its own text if you changed it, its own state and its own result.

```mermaid
stateDiagram-v2
  [*] --> draft
  [*] --> review: the key needs approval
  [*] --> scheduled
  draft --> scheduled
  review --> scheduled: approved
  review --> draft: sent back
  scheduled --> publishing: the hour has come
  publishing --> published: on every account
  publishing --> partial: on some accounts
  publishing --> failed: on none
  partial --> publishing: retry
  failed --> publishing: retry
  published --> removed: taken down
```

Approval belongs to a version. Whoever approves says which version they read, and if the post changed meanwhile, the approval does not count. When an agent changes an approved post, it goes back to review.

## Never twice

Networks do not offer a way to ask "did this already arrive?", so Vocero has to remember.

```mermaid
sequenceDiagram
  participant W as Worker
  participant D as Database
  participant N as Network
  W->>D: claim the target, only if it is still due
  W->>N: upload media
  W->>D: save each step
  W->>D: mark "on its way"
  W->>N: publish
  N-->>W: here is the link
  W->>D: save the link and remove the mark, together
```

- If the mark cannot be saved, nothing is sent.
- If Vocero stops after the mark and before the link, it finds the mark at the next start. It does not try again. It tells you that the post may be live and lets you decide.
- If an upload is interrupted, it continues with the steps that were saved.
- Clear failures of the connection are tried again after 1, 5, 15, 60 and 180 minutes. Rate limits wait as long as the network says.
- An agent that repeats a request with the same `idempotencyKey` gets the first post back.
- A lock on the data folder keeps a second Vocero from working with the same data.

## Adapters

`internal/social` defines what a network must do: describe itself and publish. Everything else is an optional interface, such as `Commenter`, `Messenger` or `Coster`. The core looks at which ones an adapter has. The app hides what is missing, and agents are told before they try.

Limits, options, setup steps and prices live in the adapter's `Info`. The composer, the checks before scheduling, the documentation for agents and [Connect a network](networks.md) all read the same facts.

## Comments and messages

Networks that push events (Instagram, Facebook, Threads, Telegram) call `/hooks/<network>`. The others are read every 2 minutes after a post or an answer, and more and more slowly, up to every 20 minutes, while nobody writes. On X every read costs money, so reading is off until you switch it on, and everything X charges for counts towards the monthly limit you set.

## Security

- Tokens and app keys are encrypted with AES-GCM. The key is `secret.key` in the data folder, or `VOCERO_SECRET`. Passwords, sessions, API keys and links are only stored as hashes.
- An API key reads, writes or manages, for some brands or all. A key whose posts need approval cannot make keys, invite people or approve anything.
- Requests to addresses that people or posts mention cannot reach private networks unless `VOCERO_PRIVATE_URLS` allows it.
- A new server on a public address only accepts its first account through a link in its log.

## Files

```
data/
  vocero.db     everything except media
  secret.key    the key that encrypts tokens
  media/        pictures and videos
```
