<p align="center">
  <img src="assets/logo.svg" width="128" alt="session-export logo">
</p>

# session-export

Export your own Session Desktop conversations to text and JSON files,
attachments included.

Unofficial tool, not affiliated with the Session project.
**Exported files are not encrypted.**

## Install

Download a binary for Linux, macOS or Windows from the
[releases](https://github.com/Chocapikk/session-export/releases), or build it:

```
go install github.com/Chocapikk/session-export/cmd/session-export@latest
```

## Usage

```
session-export list
session-export export --all --out ./export
session-export export --conv <id-or-name> --out ./export
session-export watch  --conv <id-or-name> --out ./export --interval 120
```

| Option | Meaning |
| ------ | ------- |
| `--all` | every conversation that has messages |
| `--conv ID-OR-NAME` | one conversation, by id prefix or by name; repeatable |
| `--out DIR` | output directory |
| `--format text,json` | output formats, both by default |
| `--no-attachments` | do not export attachments |
| `--since DATE` | only messages sent on or after `YYYY-MM-DD` |
| `--archive` | also keep a timestamped snapshot when a conversation changed |
| `--interval SECONDS` | `watch` only, 120 by default |
| `--profile PATH` | Session profile directory, if not the default one |
| `--password-stdin` | read the Session password from standard input |

Session can stay open. A second run only writes what changed. If the profile
has a password, the tool asks for it and never stores it.

## Output

```
export/
  <name>-<shortid>/
    conversation.json
    conversation.txt
    attachments/<sent_at>_<filename>
    archive/<YYYYMMDD-HHMMSS>.json
```

Each message has an id, a direction, an author, a body, two timestamps and its
attachments. Replies, reactions, link previews, voice messages, calls and group
events are exported too.

## Intended use

This tool is for backing up your own conversations from your own computer.

The licence only allows using it when the person whose Session profile is
read has given explicit and informed consent, free from any coercion. So it
must not be used:

- on a device, a profile or an account that is not yours, unless its owner
  agreed;
- without the knowledge of the person who owns the profile;
- to monitor, track or stalk someone;
- hidden, or run in the background on someone else's machine.

Please do not publish or pass on conversations without the consent of the
people in them either.

## Deleted messages

A message that Session removed from its database is absent from the next
export. A message that Session keeps but marks as deleted is exported as
`[deleted]`, without its text.

**A snapshot made with `--archive` keeps messages that are deleted
afterwards.**

## Safety

- Nothing is ever written to the Session profile.
- The database is read from a private temporary copy, removed on exit.
- That copy is decrypted. It lives in a temporary directory with mode 0700
  while the tool runs. If the process is killed before it can clean up, the
  directory `session-export-*` stays in the system temporary directory and
  must be removed by hand.
- Output files have mode 0600.
- No network access.

## What protects the database

Unless a password is set in Session, the key of the database is stored in
clear in `config.json`, next to the database. The conversations are then only
protected by access to the user account on the computer. With a password set in
Session, the database cannot be opened without it, by this tool or by anything
else.

The storage format and the design choices are in
[docs/internals.md](docs/internals.md).

## Licence

Copyright (c) 2026 Chocapikk.

This Source Code Form is subject to the terms of the
[MVT License, v. 1.1](LICENSE), an adaptation of the Mozilla Public License
2.0 with a consensual use restriction. The official text is at
https://license.mvt.re/1.1/.
