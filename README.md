# qui-sync

> **⚠️ EARLY DEVELOPMENT: NOT READY FOR PRODUCTION USE**
>
> Features are incomplete, APIs may change, and data loss is possible. **For testing only.** Feedback welcome.

A web UI for managing [Qui](https://github.com/autobrr/qui) automation rules as code.

## What it does

- **Publish.** Pull automations from your Qui instances, and your Global rules if you choose to, into a versioned git repo. Your tracker lists are replaced with placeholders for safe sharing. Push to GitHub when ready.
- **Subscribe.** Pull someone else's repo into your Qui. Your trackers, enabled state, and intervals are preserved on every update.
- **Backup & Restore.** Full 1:1 snapshots of every automation in a Qui instance, and of your Global rules. Run on a schedule or manually. Restore to the same instance, or migrate to a different one.
- **Auto-sync.** Keep subscribed rules in sync automatically. Per-rule opt-in, so you choose what auto-updates and what stays manual.

Files are organised as `<folder>/<Rule Name>.json`, the same convention used by community-maintained qui automation repos. qui-sync can read and write them interchangeably.

## Quick start

1. Install the container ([Unraid](#unraid) or [Docker](#docker))
2. Open `http://<your-ip>:6070`. The first run prompts you to create an admin user
3. Log in, then Settings → enter the Qui URL and an API key (see [Qui API key](#qui-api-key)) → add instances
4. Start publishing, subscribing, or backing up

For detailed walkthroughs of every feature, see **[How-To Guide](docs/how-to.md)**.

## Running

### Unraid

Search for **qui-sync** in Community Apps and install it.

### Docker

```bash
docker run -d --name qui-sync \
  -p 6070:6070 \
  -e PUID=99 -e PGID=100 \
  -v /path/to/appdata/qui-sync:/config \
  -v /path/to/appdata/qui-sync/data:/data \
  ghcr.io/prophetse7en/qui-sync:dev
```

No manual file editing needed. Config is auto-created on first run, and everything else is configured from the web UI.

## Configuration

### Environment variables

| Variable | Default | Description |
|----------|---------|-------------|
| `TZ` | `UTC` | Container time zone |
| `PUID` | `99` | User ID for file ownership |
| `PGID` | `100` | Group ID for file ownership |
| `UMASK` | `002` | File creation mask |
| `TRUSTED_NETWORKS` | *(empty)* | Addresses that may use qui-sync without a login. Comma-separated IPs or CIDRs. See [Login](#login). |
| `TRUSTED_PROXIES` | *(empty)* | Your reverse proxy's address, so qui-sync sees the real address of each visitor. IPs or CIDRs. Only needed behind a reverse proxy. |

All variables are optional.

### Volumes and ports

| | |
|---|---|
| `/config` | Settings, the Qui API key and login details |
| `/data` | Your share repository, state, backups and the repositories you subscribe to |
| `6070` | Web UI |

The container has a healthcheck that checks that the web UI answers.

### Qui API key

qui-sync talks to Qui with an API key from Qui → Settings → API Keys. Do not use a Client Proxy key. In Qui 1.38 and newer you choose what a key may do: qui-sync needs at least **Instances: Read** and **Automations: Write**. Leave the key open to all instances if you back up or share Global rules, because Qui does not give Global rules to a key that is limited to certain instances.

### Login

On your first visit you create an admin user. By default qui-sync does not ask for a login from your local network: addresses such as `192.168.x.x`, `10.x.x.x` and `172.16.x.x` to `172.31.x.x` get in without one.

That also covers a reverse proxy on the same machine or Docker network, so everyone who reaches qui-sync through the proxy would get in. Before you put qui-sync behind a reverse proxy, do one of these:

- Set `TRUSTED_PROXIES` to the proxy's address. qui-sync then checks the real address of each visitor.
- Add `authentication_required: enabled` to `/config/config.yml` and restart the container. Every visit then needs a login, also from your local network.

To choose which addresses get in without a login, set `TRUSTED_NETWORKS`. Only those addresses, and the container itself, are let in.

## Data layout

```
/config/          Config + secrets (auto-created)
/data/
├── repo/         Share-repo: push this to GitHub
├── state/        Local machine state (never pushed)
├── backups/      Archived old rule versions
└── sources/      Cloned subscription repos
```

## Support

- **Discord:** [`#qui-sync`](https://discordapp.com/channels/492590071455940612/1495687451531018352) on the [TRaSH Guides Discord](https://trash-guides.info/discord) (under Community Apps). Questions, usage help, feedback on the early-dev build.
- **GitHub issues:** [prophetse7en/qui-sync/issues](https://github.com/prophetse7en/qui-sync/issues). Bug reports.
- **Security issues:** see [SECURITY.md](SECURITY.md).

## Acknowledgments

- **[Qui](https://github.com/autobrr/qui)** by autobrr: the automation rules qui-sync publishes, subscribes to and backs up, and the API it talks to.

## Sponsoring

qui-sync is free and open source. If you like it and want to support its development, you can sponsor it on [GitHub Sponsors](https://github.com/sponsors/ProphetSe7en) or [Ko-fi](https://ko-fi.com/prophetse7en), once or monthly. Thank you either way.

## Disclaimer

qui-sync is in early development and may contain bugs that could affect your Qui automations. Always **Backup** before applying a subscription update, and keep an extra snapshot of your Qui rules outside qui-sync until the project leaves early development.

The authors are not responsible for any unintended changes to your Qui automations. **Use at your own risk.**

qui-sync is developed with active AI assistance (Claude, Anthropic) under human direction. Architectural decisions, code review, testing against real Qui instances, and releases are done by ProphetSe7en. Issues and PRs go through a human review.

## License

[MIT](LICENSE). © 2026 ProphetSe7en.
