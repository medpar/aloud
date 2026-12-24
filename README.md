<div align="center">

<img src="site/img/icon.svg" width="96" alt="">

<h1 align="center">Vocero</h1>

**The spokesperson for your agents.**
<br>
Claude Code and Codex write the posts. Vocero schedules them, publishes them<br>and brings back the answers, from one small server of your own.

[![CI](https://github.com/medpar/vocero/actions/workflows/ci.yml/badge.svg)](https://github.com/medpar/vocero/actions/workflows/ci.yml)
![14 networks](https://img.shields.io/badge/networks-14-2b2a27)
![Memory 6.5 MB](https://img.shields.io/badge/memory-6.5_MB-2b2a27)
![Speaks MCP](https://img.shields.io/badge/speaks-MCP-e8680c)

[Website](https://medpar.github.io/vocero/) &nbsp; [Get started](#get-started-in-3-minutes) &nbsp; [How it works](#how-it-works) &nbsp; [Connect a network](docs/networks.md)

<img src="site/img/week.webp" width="900" alt="A week of posts in Vocero, each with its hour, picture and networks.">

</div>

## Why Vocero

- **You ask, it gets posted.** Say "fill the rest of the week with posts for the launch" to the agent you already use. It writes them, and Vocero takes it from there.
- **Agents get it right the first time.** Every post is checked against the rules of each network before it is saved. When something is wrong, the answer says how to fix it.
- **You stay in charge.** See everything on a calendar, change a word, or switch on approval so nothing leaves without your yes.
- **Everyone who answers, in one inbox.** Comments, messages and reviews arrive together. You reply, or your agent does.
- **Posting is free on 13 of 14 networks.** Only X charges for its API. You see the price before you schedule, and you can set a limit per month.
- **You forget it is running.** One program and one file of data. No database server, no queue, no search engine.

| | Vocero | Postiz 1.47.0 |
| --- | --- | --- |
| Memory while nothing happens | 6.5 MB | 2,280 MB |
| Space on disk | 24.7 MB | 9,800 MB |
| Containers | 1 | 6 |

<sub>Measured on 23 December 2026 on the same Linux machine, 90 seconds after both had started and served their first pages. Postiz ran from its own Docker Compose file, without its optional debugging tools. After 5,000 posts and 12,000 requests, Vocero used 25 MB.</sub>

## Get started in 3 minutes

**1. Start it.** You need Docker.

```bash
git clone https://github.com/medpar/vocero
```

```bash
cd vocero && docker compose up -d --build
```

Open <http://localhost:4180>, create your account, and connect a network under **Accounts**. Bluesky takes a minute.

**2. Introduce your agent.** For Claude Code:

```bash
claude mcp add --scope user --transport http vocero http://localhost:4180/mcp
```

```bash
claude mcp login vocero
```

For Codex, Cursor and the Claude app, the **Agents** page has the exact lines.

**3. Ask for something.**

> Write three posts about our Android launch and queue them for next week.

**Just looking?** The demo opens a calendar app company with sample posts and simulated networks. Nothing leaves your computer.

```bash
docker compose run --rm --service-ports vocero demo
```

## How it works

<img src="site/img/flow.webp" width="900" alt="Claude Code, Codex, Cursor, your own code, or you in the app send a post to Vocero. It checks the rules of every network, tells you what it will cost, waits for the hour or for your yes, publishes, and tries again if it must. The post goes to 14 networks, and comments, messages and results come back the same way.">

## A look inside

<table>
<tr>
<td width="50%"><img src="site/img/compose.webp" alt="Writing a post, with the accounts, the date and what X will charge for it."></td>
<td width="50%"><img src="site/img/inbox.webp" alt="The inbox with comments and messages from every network."></td>
</tr>
<tr>
<td><b>Write once, fit each network.</b> Change the words or the pictures for one network and leave the rest alone.</td>
<td><b>Answer from one place.</b> Reply, like, hide or delete, and keep notes about the people you talk to.</td>
</tr>
<tr>
<td><img src="site/img/stats.webp" alt="Results of the last 30 days, with the hours when posts do best."></td>
<td><img src="site/img/agents.webp" alt="The agents page, with keys and the steps to connect Claude Code."></td>
</tr>
<tr>
<td><b>See what worked.</b> Best posts and best hours, per account and per day, with CSV export.</td>
<td><b>Decide what each agent may do.</b> Read, write or manage, for one brand or all, with or without your approval.</td>
</tr>
</table>

And also: weekly queues, threads, first comments, repeating posts, up to 200 posts at once, a media library with alt text, short links that count clicks, automations ("someone comments *guide*, send them the link"), RSS to posts, approval links for clients, teams with roles, separate brands, and signed webhooks.

## Networks

| | Posting | Comments | Messages | Results | What you need |
| --- | --- | --- | --- | --- | --- |
| Instagram | Free | Yes | Yes | Yes | A professional account and your own Meta app |
| Facebook | Free | Yes | Yes | Yes | A Page and your own Meta app |
| Threads | Free | Yes | | Yes | Your own Meta app |
| X | $0.015, or $0.20 with a link | Yes | Yes | Yes | Prepaid credits at X |
| LinkedIn | Free | Pages | | Pages | Your profile works at once. Pages need LinkedIn's approval |
| TikTok | Free | | | Yes | Posts arrive as drafts in TikTok until it audits your app |
| YouTube | Free | Yes | | Yes | Your own Google project |
| Pinterest | Free | | | Yes | Pins are public once Pinterest has reviewed your app |
| Google Business | Free | Reviews | | Profile | Google approves each project by hand |
| Bluesky | Free | Yes | Yes | Yes | An app password |
| Mastodon | Free | Yes | Yes | Yes | Nothing. You sign in on your server |
| Telegram | Free | Yes | Yes | Members | A bot of yours |
| Discord | Free | Yes | | Yes | A webhook or a bot |
| Slack | Free | Yes | | Yes | A webhook or a bot |

Vocero only uses the official access of each network, with your own developer app where one is needed. [Connect a network](docs/networks.md) has every step.

## For AI agents

Vocero offers the same operations everywhere, so use what suits you:

| | |
| --- | --- |
| **MCP** | `http://localhost:4180/mcp`. Sign in with the browser or send a key |
| **REST** | `http://localhost:4180/v1`, described in `/openapi.json` and `/llms.txt` |
| **Command line** | `vocero post "Huso for Android is out." --to bluesky,threads --at "friday 18:00"` |
| **Skill** | `/skill.md` teaches Claude Code and Codex to write for each network |

```bash
curl http://localhost:4180/v1/posts -H "Authorization: Bearer $VOCERO_KEY" -d '{
  "text": "Huso for Android is out today. Same calendar, smaller pocket.",
  "to": ["instagram", "bluesky"],
  "at": "friday 18:00",
  "media": ["https://example.com/android.jpg"],
  "custom": {"bluesky": {"text": "Huso for Android is out. Your calendar now fits in a smaller pocket."}}
}'
```

An agent that repeats a request gets the same post back, not a second one. If a network never confirmed a post, Vocero stops and asks you instead of guessing.

## Self-host it

Vocero runs on any small machine: a cheap server, a Raspberry Pi, the computer under your desk. Instagram, Threads, Google Business and TikTok photos need it to have a public HTTPS address, because they fetch your pictures from there. [Run it on a server](docs/deploy.md) covers that, backups and updates.

Your passwords and tokens stay on your server, encrypted. Vocero talks to the networks directly and sends nothing to anyone else.

## Development

You need [Go](https://go.dev/dl/) 1.27 and [Bun](https://bun.sh).

```bash
make demo
```

[AGENTS.md](AGENTS.md) explains the code to people and agents who want to change it, and [Architecture](docs/architecture.md) shows how the parts fit.

## Built with

Go, SQLite, Preact and [Archivo](https://github.com/Omnibus-Type/Archivo). That is all of it.
