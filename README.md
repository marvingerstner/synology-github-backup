# GitHub Backup for Synology

A DSM 7 package that backs up your GitHub repositories to your Synology once a
day at a time you choose, prunes old archives after a retention period you
choose, and reports the result by e-mail.

Unpack an archive and you get **one folder per branch, holding that branch's
files** — ready to open, copy or upload again, with no git involved. Next to
them sits the **complete mirror** with every commit and tag, for when you need
the full repository back.

The interface speaks English, German and French, switchable at any time.

![Overview](docs/screenshots/overview.png)

---

## Why

GitHub is not a backup. An account can be locked, a repository deleted by
accident, a token leaked and abused. This package keeps its own copy on
hardware you own, on a schedule, without you having to remember anything.

## Features

- **Complete mirrors** — every branch, every tag, the full commit history
- **Files you can actually use** — each branch is checked out into its own
  folder inside the ZIP
- **Scheduled once a day** at a time you pick, with its own time zone,
  independent of DSM's settings
- **The selection kept up to date for you**, optionally: repositories created
  later join the backup by themselves, deleted ones drop out and are named in
  the report
- **Retention** in days, with a hard guarantee that the most recent archive is
  never deleted
- **E-mail reports** over SMTP — after every run, only on failures, or never,
  each one linking straight back to the interface on the NAS
- **One package for every DiskStation** — x86-64, ARM64 and ARMv7 binaries ship
  together and the right one is picked at startup
- **No dependencies** — no Python, no Node.js, no Git Server package required

## Requirements

- Synology DSM 7.0 or newer
- A GitHub personal access token
- Free space on a shared folder for the archives

## Installation

Grab the `.spk` from the [releases page](../../releases), or build it yourself
(see below), then:

1. **Package Center → Settings → Trust Level**, set it to *Any publisher*.
   DSM refuses unsigned packages otherwise.
2. **Package Center → Manual Install**, upload the `.spk`.
3. Open the app from the DSM main menu.
4. Choose a password for the interface on first launch.

The interface listens on port **8477**. If DSM's firewall is on, allow that
port once.

Upgrading works the same way: install the new `.spk` over the old one. Your
settings, the selected repositories and the run history are kept, and so are
the archives. What changed in each version is in [CHANGELOG.md](CHANGELOG.md).

## Setup

### GitHub token

Under *Settings → GitHub*, paste a personal access token:

- **Fine-grained:** access to the repositories you want, permission
  *Contents: Read-only*
- **Classic:** the `repo` scope

The token is stored encrypted and never appears in any log line.

### Let the app write to your folder

The service runs as its own unprivileged system account, not as root. To let it
write into the folder you picked, grant that account access once:

> Control Panel → Shared Folder → select the folder → Edit → Permissions →
> switch the dropdown at the top to **System internal user** → set the app's
> account to **Read/Write**

DSM assigns the exact account name itself. The *Check folder* button in the
settings tells you whether it works and, if not, shows these instructions with
the real name filled in.

![Settings](docs/screenshots/settings.png)

### Pick your repositories

*Repositories* lists everything the token can see, across your own account and
any organisation you belong to. Tick what should be backed up.

*Back up new repositories automatically* hands the upkeep of this list to the
app. Every run begins by reading your account, and then:

- a repository that has turned up since the last run joins the selection by
  itself, so you do not have to remember to come back here;
- a repository the account no longer holds leaves the selection, so it is not
  retried on every run from now on.

Both are named in the e-mail report. Anything you untick yourself stays
unticked — the app remembers which repositories it has already offered you,
and only genuinely new ones are adopted. Archives already written are never
deleted by this: a repository that leaves the selection keeps everything that
was backed up while it was in it, and a repository that comes back later is
adopted again.

The flip side is worth knowing: the app cannot tell a deleted repository from
one the token stopped being allowed to see. If an organisation changes your
access, those repositories leave the selection too. The report says which ones,
the archives stay where they are, and ticking them again is all it takes. The
one case that is caught is a token that lost everything at once: if the account
lists no repositories at all, the selection is left alone and the run reports
the repositories as failures instead.

![Repositories](docs/screenshots/repositories.png)

### Schedule

Time and time zone live under *Settings → Schedule*, defaulting to 03:00,
`Europe/Berlin`. The zone database is compiled into the binary, so daylight
saving changes do not depend on how DSM is configured.

If the Synology was switched off at the scheduled time, the run happens after
the next start on the same day. On the day you install the package this
deliberately does **not** happen, so setting things up does not immediately
kick off a full backup.

## How archives are laid out

```
<destination folder>/
├── octocat__personal-website/
│   ├── octocat__personal-website_2026-08-29_0300.zip
│   └── octocat__personal-website_2026-08-30_0300.zip
└── octocat__dotfiles/
    └── octocat__dotfiles_2026-08-30_0300.zip
```

Every repository gets its own folder; every archive carries the date and time
in its name. Inside an archive:

```
octocat__personal-website_2026-08-30_0300.zip
├── BACKUP_INFO.txt
├── main/                     ← default branch, files ready to use
│   ├── README.md
│   ├── index.html
│   └── src/app.js
├── develop/
│   └── ...
├── feature/contact-form/     ← slashes in branch names become folders
│   └── ...
└── personal-website.git/     ← complete history
```

The default branch comes first, the rest follow alphabetically. Executable
files keep their executable bit and symbolic links stay links.

Each branch is a full copy of the files, so an archive grows with the number of
branches: a repository with twenty branches contains its files twenty times.

A repository with no commits yet — one created on GitHub and not pushed to —
is backed up too. The archive holds the empty repository and a `BACKUP_INFO.txt`
saying so, and the report lists it as *Empty* rather than *OK*, so an archive of
a few kilobytes is never mistaken for a backup that quietly lost something.

## Retention

After a successful run, archives older than the retention period are deleted —
except that **the most recent archive is always kept**, however old it is.
Without that rule, a NAS that had been switched off for longer than the
retention period would wake up and delete the only copy it had.

Only repositories whose backup succeeded in that run are swept. A repository
whose clone failed keeps its history untouched.

## Restoring

**Just the files**, for instance to upload them again through a browser: unpack
the archive, open the folder of the branch you want, use its contents. That is
all.

**The whole repository including its history:**

```bash
unzip octocat__personal-website_2026-08-30_0300.zip -d restored
git clone restored/personal-website.git personal-website
```

Each archive contains `BACKUP_INFO.txt` listing the repository URL, the
timestamp, every backed-up branch with its file count and size, and both routes
back.

## E-mail reports

Under *Settings → E-mail notification*, enter the SMTP server, the encryption
(STARTTLS, SSL/TLS or none), credentials, sender and recipient. *Send report*
decides whether you hear about every run, only failures, or nothing. *Send test
e-mail* checks the connection immediately instead of waiting for the next run.
*Language of the notification* is separate from the language of the interface,
for when the report goes to someone who reads a different one.

The report names the number of repositories backed up, the data written,
archives removed, any repository that was adopted automatically or has gone
missing, any repository that is still empty, and every individual failure.

Every report also carries a link to this interface on the NAS, so a failure
notification is one click away from the log. The address is detected the first
time you sign in, and it is detected as an IP address rather than a host name:
a report is often read on a phone or at the office, where the name the NAS
answers to at home may not resolve. If the Synology is reached some other way —
a DDNS host name, a reverse proxy — put that address into *Address of this
interface* under *Settings → E-mail notification*; saving the field empty asks
for a fresh detection.

![Log](docs/screenshots/log.png)

## Operating

| | |
|---|---|
| Configuration and state | `/var/packages/GitHubBackup/var/` |
| Log | `/var/packages/GitHubBackup/var/app.log` |
| Binaries | `/var/packages/GitHubBackup/target/bin/` |
| Port | 8477 |

Settings survive an update: `preupgrade` sets aside `config.json`, `state.json`
and the encryption key, `postinst` puts them back. Uninstalling deliberately
leaves the state directory in place, and the archives themselves live in your
own shared folder and are never touched.

## Security

- The interface is password protected; sessions expire after twelve hours.
- The token and the SMTP password are stored AES-GCM encrypted in
  `config.json`. The key lives in `var/.key` with mode `0600`.
- The interface password is stored as a PBKDF2-SHA256 hash with a random salt,
  never in clear text.
- Every write request requires a CSRF token.
- The token is never passed to git on the command line, where it would end up
  in the process list that any user of the NAS can read.
- Anything that looks like a GitHub token is stripped from every log line.
- The package requests **no root privileges**.

The connection is plain HTTP on the local network. For access from outside, put
a DSM reverse proxy with HTTPS in front of it.

## Building

```bash
./build.sh              # produces dist/GitHubBackup-1.1.0-0001.spk
./build.sh 1.2.0-0001   # with your own version number
```

Go 1.24 or newer is required. Icons are rendered with `rsvg-convert`, falling
back to `sips` on macOS.

The package is `noarch`: it bundles one binary per CPU family and
`start-stop-status` picks the right one at startup, so a single `.spk` installs
on any DiskStation.

## Development

```bash
go test ./...
go run ./cmd/githubbackup --var-dir ./dev/var --port 8477 --stderr
```

Then open `http://localhost:8477`. The web interface is embedded in the binary
with `go:embed` — there is no frontend build step and no runtime dependency on
anything external.

Cloning uses the system `git` when one is present, which is faster and lighter
on memory for large repositories. When it is missing, a bundled pure-Go
implementation takes over. Both paths are covered by a round-trip test that
clones a repository, archives it, unpacks it and checks it out again.

## Support

Questions, bug reports and suggestions: open an
[issue](../../issues) or write to <hello@marvin-gerstner.de>.

## Licence

MIT, see [LICENSE](LICENSE). The GitHub logo is a trademark of GitHub, Inc.,
used here only to identify the service this tool talks to. This project is not
affiliated with or endorsed by GitHub, Inc. or Synology Inc.
