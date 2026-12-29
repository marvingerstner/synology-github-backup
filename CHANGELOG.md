# Changelog

All notable changes to this package are recorded here. Versions follow
[semantic versioning](https://semver.org/); the four-digit suffix in a package
file name (`1.2.0-0001`) is DSM's build number and carries no meaning of its
own.

Settings survive an upgrade. `config.json`, `state.json` and the encryption key
are set aside before the old version is removed and put back afterwards, and
every release reads the configuration file written by the one before it.

## [Unreleased]

### Added

- **French translation** of the interface, the e-mail report, the archive's
  `BACKUP_INFO.txt` and the package description.

### Changed

- **The first screen speaks your language.** It opens in the language of the
  browser, or in English when no translation matches. The language selector now
  comes first and takes effect immediately, before a password is chosen.

## [1.2.0] — 2026-12-05

### Added

- **Automatic upkeep of the repository selection.** A new checkbox on the
  *Repositories* screen, *Back up new repositories automatically*. Every run now
  begins by reading the account: a repository created since the last run joins
  the selection on its own, and one the account no longer holds leaves it, so it
  is not retried on every run from then on. Both are named in the report.
  Repositories you untick yourself stay unticked — the app records which ones it
  has already offered you and adopts only genuinely new ones. Archives already
  written are never deleted by this, and a repository that comes back later is
  adopted again.
- **A link to the interface in every report.** A failure notification is now one
  click away from the log. The address is detected when you sign in and is
  recorded as an IP address rather than a host name, because a report is often
  read on a device that cannot resolve the name the NAS answers to at home.
  *Address of this interface* under *Settings → E-mail notification* overrides
  it for a DDNS name or a reverse proxy; saving the field empty asks for a fresh
  detection.
- **A separate language for the notification.** *Language of the notification*
  is independent of the language of the interface, for when the report goes to
  someone who reads a different one.
- **Empty repositories are named as such.** A repository with no commits yet is
  backed up like any other and the report lists it as *Empty* rather than *OK*,
  so an archive of a few kilobytes is never mistaken for a backup that quietly
  lost something. The archive's `BACKUP_INFO.txt` says the same.

### Changed

- **The report has been redesigned** in the visual language of the interface:
  the same palette, the same tiles and tables, a status badge, and the GitHub
  mark in the header. The picture is embedded in the message rather than linked,
  so it survives the usual "do not load remote images" setting.
- **Wording no longer assumes the backup runs at night.** The schedule has been
  configurable from the start; the interface, the package description and the
  documentation now say so.

### Fixed

- **A repository with no commits aborted its backup on a NAS without git.** The
  built-in clone implementation — the one used when no git binary is installed,
  which is the configuration this package is built for — deletes its destination
  again when it finds the remote empty, leaving the archive step with nothing to
  open. The run reported `archive_failed` for a repository that was perfectly
  healthy, every single time. The empty repository is now created so the archive
  can document it.
- **The English `BACKUP_INFO.txt` carried a German phrase** where a repository
  had no commits. Both languages now have their own wording.
- **Two settings saved at the same moment could overwrite each other.** Saving
  the configuration read, changed and wrote it without holding a lock across the
  three steps, so a backup run recording a newly found repository while the
  browser saved the settings could lose one of the two changes.

## [1.1.0] — 2026-08-30

Initial release.

- Complete mirrors of selected GitHub repositories as dated ZIP archives: every
  branch, every tag, the full history.
- One folder per branch inside the archive, holding that branch's files ready to
  use without git.
- Daily schedule with its own IANA time zone, independent of DSM's settings, and
  a catch-up run if the Synology was switched off at the time.
- Retention in days, with the most recent archive always kept.
- E-mail reports over SMTP: after every run, only on failures, or never.
- German and English interface, protected by its own password; the GitHub token
  and the SMTP password are encrypted at rest.
- One package for every DiskStation — x86-64, ARM64 and ARMv7 binaries ship
  together and the right one is picked at startup.

[1.2.0]: https://github.com/marvingerstner/synology-github-backup/releases/tag/v1.2.0
[1.1.0]: https://github.com/marvingerstner/synology-github-backup/releases/tag/v1.1.0
