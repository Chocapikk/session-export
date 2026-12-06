# Internals

Notes on how Session Desktop stores its data and on the design choices of
session-export. The README has the short version.

## How Session Desktop stores the data

These points were checked against the Session Desktop 1.18.5 source and
against a database created by Session Desktop 1.18.1 on Linux.

### Profile directory

Session Desktop is an Electron application whose product name is `Session`. A
production build keeps its profile in the standard Electron user data
directory:

| System  | Directory                                 |
| ------- | ----------------------------------------- |
| Linux   | `$XDG_CONFIG_HOME/Session`, by default `~/.config/Session` |
| macOS   | `~/Library/Application Support/Session`   |
| Windows | `%APPDATA%\Session`                       |

The tool also looks in `~/.var/app/network.loki.Session/config/Session`
(Flatpak) and `~/snap/session-desktop/current/.config/Session` (Snap). These
two paths, and the macOS and Windows ones, were not checked on a real
installation. Development builds use `Session-<environment>` instead; pass such
a directory with `--profile`.

Inside the profile:

- `sql/db.sqlite`, with `db.sqlite-wal` and `db.sqlite-shm`: the SQLCipher 4
  database, in WAL mode.
- `config.json`: field `key`, 64 hexadecimal characters, used as a raw key.
- `attachments.noindex/`: attachments, encrypted at rest.

### Password

When the user sets a password in Session, the database is rekeyed with the
password itself and `config.json` gets `"dbHasPassword": true`. The `key` field
stays in `config.json` but no longer opens the database.

- A password that contains anything other than hexadecimal digits is given to
  SQLCipher as a passphrase. SQLCipher derives the key with PBKDF2-HMAC-SHA512,
  256000 iterations, and the salt stored in the first 16 bytes of the database.
- A password made only of hexadecimal digits is given to SQLCipher as a blob
  literal (`x'...'`). SQLCipher reads 64 digits as a raw key and 96 digits as a
  raw key followed by a salt. Anything else is treated as a passphrase made of
  the literal text, quotes included.

The tool supports both cases. It asks for the password in the terminal without
echo, or reads it from standard input with `--password-stdin`. The password is
kept in memory for the duration of the process and is never written anywhere.
Without a terminal and without `--password-stdin`, a protected profile is
refused with a clear message. A wrong password or key is always detected,
because every page of the database is authenticated before it is decrypted.

### Schema versions

Session records its migrations in the table `loki_schema`; the highest
`version` is the schema version. Session migrates the database to its latest
version each time it starts. The latest is 58 in Session 1.18.5.

Every migration up to 58 was read in the Session Desktop repository on GitHub.
What matters to this tool:

| Version | Change |
| ------- | ------ |
| 16 | `messages.isDeleted` is added. |
| 24 | The conversation fields, among them `nickname` and `displayNameInProfile`, move from a JSON blob to columns. |
| 30 | The id of a community changes from `publicChat:...` to the URL of the room. |
| 54 | `messages.isDeleted` changes from a boolean to a number. Any non-zero value means deleted. |

The message columns the tool reads (`type`, `source`, `body`, `sent_at`,
`received_at`, `conversationId`, `json`) exist since the first versions. No
later migration, 57 and 58 included, touches a table or column the tool reads.

So the tool reads every schema from 24 to 58, and both community id formats.

- Below 24, the database is refused with a clear message. Opening the profile
  once with a current Session Desktop migrates it.
- Above 58, the version did not exist when the tool was written. The tool
  prints a warning and reads the database.
- In every case it first checks that each table and column it reads exists,
  and it refuses the database if one is missing.

### Conversations and messages

- Table `conversations`: `id`, `type`, `nickname`, `displayNameInProfile`.
  The label is the nickname if there is one, else the profile name.
- The `type` column is `private`, `group` or `groupv2`.
  - A community is a row of type `group` whose id is the URL of the room.
  - A group is a row of type `groupv2` (id starting with `03`) or a legacy
    group of type `group` (id starting with `05`).
  - "Note to Self" is the private conversation whose id is the account id of
    the user, stored in table `items`, row `number_id`, as `<id>.<device>`.
- Table `messages`: `id`, `conversationId`, `type` (`incoming` or `outgoing`),
  `source`, `body`, `sent_at`, `received_at`, `isDeleted`, `json`. Timestamps
  are milliseconds since the Unix epoch.
- The author of a message, in a group or a community as well, is the account
  id in `source`.
- The `json` column holds the rest: `attachments` (`path`, `fileName`,
  `contentType`, `size`, `flags`), `quote` (`author`, `timestamp`), `reacts`
  (emoji to count), `preview` (`url`, `title`), `callNotificationType` and the
  other event fields, such as group updates. A voice message is an attachment
  whose `flags` have bit 1 set.

### Attachments

Files under `attachments.noindex/` are encrypted with libsodium
`crypto_secretstream_xchacha20poly1305`: a 24 byte header, then a single chunk
that carries the final tag. The key is in table `items`, row
`local_attachment_encrypted_key`, as hexadecimal inside a small JSON value.

## Design decisions

### Reading SQLCipher: no binding, pure Go

The options that were compared:

| Option | cgo | Notes |
| ------ | --- | ----- |
| `github.com/mutecomm/go-sqlcipher/v4` | yes | Bundles SQLCipher 4.4.2. Last release in December 2020. It builds with a current GCC and opens a Session database. |
| `github.com/thinkgos/go-sqlcipher` | yes | Bundles SQLCipher 4.6.1. Last release in April 2025. |
| `github.com/xeodou/go-sqlcipher` | yes | Bundles SQLCipher 4.3.0. No release, last change in July 2020. |
| `github.com/mattn/go-sqlite3` linked to a system `libsqlcipher` | yes | Needs the library on the machine, so it is not a single binary. |
| `internal/sqlcipher` and `modernc.org/sqlite` | no | Retained. |

Every real binding needs cgo. With cgo, `go install` only works on a machine
with a C compiler, and each release binary must be built on or for its own
platform.

The tool only reads, and it already works on a private copy. So it does not
need a SQLCipher engine. `internal/sqlcipher` decrypts the copied database file
and applies the committed frames of its write-ahead log, which gives a plain
SQLite file. `modernc.org/sqlite`, a maintained pure Go SQLite, then reads that
file. The SQLCipher 4 file format is small and stable: AES-256-CBC per page, an
HMAC-SHA512 per page, and PBKDF2-HMAC-SHA512 for passphrases. All of it is in
the Go standard library.

How it was validated:

- On a real profile with Session running and a write-ahead log of several
  megabytes, the pure Go reader and SQLCipher 4.4.2 (through the mutecomm
  binding) were given the same files. Row counts and content checksums of the
  tables were identical, and `PRAGMA integrity_check` returned `ok` on the
  decrypted file.
- The four key forms (passphrase, short blob literal, 64 digit raw key, 96
  digit raw key with salt) were checked on databases created by SQLCipher
  4.4.2 itself.

The limits of this choice:

- Only the default settings of SQLCipher 4 are supported. That is what Session
  uses. A database with other settings is refused, not misread.
- The decrypted copy exists on disk, in the private temporary directory, while
  the tool runs.

### Decrypting attachments: streaming, in `internal/attach`

Session encrypts a whole attachment as a single secretstream chunk. The
libsodium API, and the Go libraries that follow it such as
`github.com/openziti/secretstream`, decrypt a chunk in one call, so they need
the complete file in memory, twice: once encrypted and once decrypted.

`internal/attach` implements the pull side of that single chunk as a stream
instead, on top of `golang.org/x/crypto` (HChaCha20, ChaCha20 and Poly1305).
The file goes through the MAC and the cipher in blocks of 64 KiB, so the memory
used does not depend on the size of the attachment.

The MAC of a chunk sits at its end, so nothing is authenticated before the last
byte is read. The export therefore reads each attachment twice. The first pass
only checks the MAC. The second pass decrypts to a temporary file, which takes
its final name once it is complete. A damaged attachment or a wrong key writes
nothing, and unauthenticated plaintext never reaches the output directory.

It is checked against vectors produced by libsodium 1.0.22 through its C API,
for message sizes on both sides of the 16 and 64 byte boundaries, and a test
verifies that decrypting a 48 MiB attachment allocates less than 1 MiB.

### Licence

MVT License 1.1, see `LICENSE`. No code was copied or translated from Session
Desktop; its source was only read to learn the storage format. The
dependencies are under the BSD 3-Clause and MIT licences.
