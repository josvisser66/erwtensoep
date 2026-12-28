# erwtensoep — a homegrown backup tool

Erwtensoep stores deduplicated backups in a directory, on S3 or in Azure Blob
Storage. It keeps multiple versions of a path and can read repositories
packed as tar, gzip tar or ZIP files.

[Quick start](#quick-start) · [All commands](#commands) ·
[Codex plugin](#codex-plugin) · [Interactive shell](#browsing-an-archive) · [User manual](docs/user-manual.md) ·
[Technical manual](docs/technical-manual.md) · [Changes](CHANGES.md)

## Quick start

Run these commands from the project directory. The example leaves the source,
repository and restored copy in a temporary directory for inspection.

```sh
make build
demo=$(mktemp -d)
mkdir "$demo/source"
printf 'My first backup\n' > "$demo/source/notes.txt"
repo="$demo/archive"
./bin/erwtensoep -a "$repo" init
./bin/erwtensoep -a "$repo" merge "$demo/source"
./bin/erwtensoep -a "$repo" snapshot create first
./bin/erwtensoep -a "$repo" verify
./bin/erwtensoep -a "$repo" --snapshot first restore --latest -o "$demo/restored" notes.txt
cmp "$demo/source/notes.txt" "$demo/restored/notes.txt"
```

A successful `cmp` prints nothing. Run `make test` for the full test suite or
`make test-filegen` to replay the seeded backup histories. The
[filegen guide](cmd/testdata/filegen/README.md) explains how to generate and
replay additional workloads.

## Codex plugin

Build and install the local plugin from this checkout with Go and the Codex CLI.

```sh
make plugin
codex plugin marketplace add "$PWD"
codex plugin add erwtensoep@erwtensoep-local
```

In a new Codex conversation, try “Use Erwtensoep to preview organizing the
loose files in `@work` into folders by year. Show me the proposed links.”
Replace `@work` with a configured repository name or an absolute archive path.

The skill prefers archive hard links. Each new path shares the data of one
file version (latest by default) and leaves the original path and history
intact. Ask for a move or rename to relocate all versions together.
On version 1 a move saves the original layout as a named snapshot. See the
[MCP and snapshot guide](docs/user-manual.md#mcp) for access controls,
encrypted archives and examples.

## Commands

Use `erwtensoep -a REPOSITORY COMMAND [OPTIONS] [ARGUMENTS...]`. The examples
below assume `erwtensoep` is on your `PATH`. From the source tree, use
`./bin/erwtensoep` instead. Each command links to its manual entry.

- Select a [repository location](#repository-locations) with `-a` or configure
  a default. For `merge_repo`, `replicate`, `migrate` and `heal`, `-a` selects
  the **destination** and `SOURCE` is the repository to read.
- Use `--snapshot NAME` to read a saved view. Use `--read-only` to protect a
  writable repository, including during interactive browsing.
- Run `erwtensoep --help` or `erwtensoep snapshot create --help` without an
  archive. For the `help` and `completion` commands, `-a memory://` supplies
  a temporary repository when no default is configured.

### Back up and restore

| Command | Purpose |
| --- | --- |
| [`init`](docs/user-manual.md#init) | Create an empty repository. Use `--encrypt` for encryption. Version 1 is the default. |
| [`merge SOURCE...`](docs/user-manual.md#merge-source) | Import directories or the contents of `.tar`, `.tar.gz` and `.tgz` files. |
| [`ls [PATTERN...]`](docs/user-manual.md#ls-pattern) | List matching archive paths, sizes, timestamps and version counts. |
| [`history PATH`](docs/user-manual.md#history-path) | Show all saved versions of one path and which snapshots retain them. |
| [`ln SOURCE DESTINATION`](docs/user-manual.md#ln-source-destination) | Give a file version another path without copying data. Use `ln --batch FILE` for an atomic batch. |
| [`restore -o DIRECTORY PATTERN...`](docs/user-manual.md#restore--o-directory-pattern) | Restore selected files and symlinks. Use `--latest` to skip version prompts. |
| [`export -o FILE [PATTERN...]`](docs/user-manual.md#export--o-file-pattern) | Write the latest selected files to an unencrypted tar or gzip tar. Use `-o -` for stdout. |
| [`rm PATTERN...`](docs/user-manual.md#rm-pattern) | Select saved versions for removal and confirm before deleting. |

### Browse and compare

| Command | Purpose |
| --- | --- |
| [`file PATH`](docs/user-manual.md#file-path) | Inspect media metadata in the first block of the latest file version. Use `--json` for scripts. |
| [`cli`](docs/user-manual.md#cli) | Open the [interactive shell](#browsing-an-archive) to browse, read or restore files, link or remove versions, or place tombstones. |
| [`mc`](docs/user-manual.md#mc) | Browse two panels, inspect entries, view text, restore or move paths, delete files or place tombstones. |
| [`mcp`](docs/user-manual.md#mcp) | Serve local Codex tools to inspect archives, preview and apply moves, and manage snapshots. |
| [`mount DIRECTORY`](docs/user-manual.md#mount-directory) | Mount a read-only view in an empty directory using FUSE or macFUSE. |
| [`stats`](docs/user-manual.md#stats) | Report file and block sharing, compression and stored sizes. |
| [`diff [RIGHT]`](docs/user-manual.md#diff-right) | Compare visible files and metadata across repositories or snapshots. |
| [`compare [LEFT] RIGHT`](docs/user-manual.md#compare-left-right) | Compare physical repository files in both directions, including unindexed objects. |

### Manage snapshots and storage

| Command | Purpose |
| --- | --- |
| [`snapshot`](docs/user-manual.md#snapshot-commands) | Manage named read-only views of version 1 repositories. |
| [`snapshot create NAME`](docs/user-manual.md#snapshot-create-name) | Capture the live index and all saved versions without copying data. |
| [`snapshot list`](docs/user-manual.md#snapshot-list) | List snapshot names, generations and creation times. Alias `snapshot ls`. |
| [`snapshot delete NAME`](docs/user-manual.md#snapshot-delete-name) | Remove a snapshot and release data only it retains. Alias `snapshot rm`. |
| [`prune`](docs/user-manual.md#prune) | Apply version or snapshot retention rules. Preview with `--dry-run`. |
| [`gc`](docs/user-manual.md#gc) | Collect unreachable objects and obsolete index segments. Preview with `--dry-run`. |
| [`passwd`](docs/user-manual.md#passwd) | Replace repository passwords, or use `--add` to keep existing passwords and add another. |

### Exclude paths permanently

**Adding a tombstone deletes every matching version from the live archive
and all named snapshots.** It also blocks that path and everything below it
from future imports. Use a literal archive-relative path. For example,
`projects/cache` also covers `projects/cache/data` and leaves `projects/cache2` alone.

```sh
erwtensoep -a @work tombstone add --dry-run projects/cache
erwtensoep -a @work tombstone add projects/cache
erwtensoep -a @work tombstone list
erwtensoep -a @work tombstone export "$HOME/backup-source"
```

In [`cli`](#browsing-an-archive), run `tombstone add projects/cache`
or `tombstone projects/cache`. In [`mc`](#two-panel-archive-file-manager),
select a file, link or directory and press **F7** or **t**. Check the
affected versions and snapshots before confirming.

| [Tombstone commands](docs/user-manual.md#tombstone-commands) | Purpose |
| --- | --- |
| [`tombstone add PATH...`](docs/user-manual.md#tombstone-add-path) | Preview with `--dry-run`. Without it, confirm the permanent deletion or use `--yes`. |
| [`tombstone list`](docs/user-manual.md#tombstone-list) | List blocked paths. Alias `tombstone ls`. |
| [`tombstone export [DIRECTORY]`](docs/user-manual.md#tombstone-export-directory) | Add missing rules to `.erwtensoep` in the source directory, defaulting to the current directory. |
| [`tombstone remove PATH...`](docs/user-manual.md#tombstone-remove-path) | Allow future imports again. Deleted versions stay deleted and exported rules remain in place. |

Export is optional. The repository already enforces its own markers.
Exported rules such as `/projects/cache` apply when other repositories
import the same source. Use tombstone-aware versions of erwtensoep for
all writers to keep markers intact.

### Copy, check and repair

| Command | Purpose |
| --- | --- |
| [`merge_repo SOURCE`](docs/user-manual.md#merge_repo-source) | Import missing live versions, reusing blocks and using hard links or server-side copies when possible. |
| [`replicate SOURCE`](docs/user-manual.md#replicate-source) | Copy missing versions and snapshots while retaining destination history. |
| [`migrate SOURCE`](docs/user-manual.md#migrate-source) | Convert a version 0 repository into a separate, empty version 1 destination. |
| [`verify`](docs/user-manual.md#verify) | Check indexed data and stored objects, including snapshot data. Use `--shallow` for presence checks. |
| [`fsck`](docs/user-manual.md#fsck) | Inspect the storage layout and offer repairs. Use `-n` to check without making changes. |
| [`heal SOURCE`](docs/user-manual.md#heal-source) | Replace missing or damaged objects with verified copies from another repository. |
| [`recover`](docs/user-manual.md#recover) | Resolve interrupted writes, list available indexes or explicitly restore a backup index. |
| [`rebuild`](docs/user-manual.md#rebuild) | Construct a separate candidate index from stored metadata. |

### Configure and get help

| Command | Purpose |
| --- | --- |
| [`config [COMMAND]`](docs/user-manual.md#config-command) | Validate configuration and show effective settings with secrets redacted. Use `--check` for validation alone. |
| [`config encrypt`](docs/user-manual.md#config-encrypt) | Encrypt literal S3 and Azure credentials in `~/.erwtensoep.json`. |
| [`help [COMMAND]`](docs/user-manual.md#help-command) | Show general or command help. The `--help` flag works without a repository. |
| [`completion SHELL`](docs/user-manual.md#completion-shell) | Generate a completion script with `completion bash`, `completion zsh`, `completion fish` or `completion powershell`. |
| [`hello`](docs/user-manual.md#hello) | Print a greeting to check the executable. |
| [`recipe`](docs/user-manual.md#recipe) | Print a Dutch pea soup recipe. |

## Inspect archived media

[`file`](docs/user-manual.md#file-path) reads the first data block of an
archived file without restoring it. Both index formats support this command.

```sh
erwtensoep -a @work file photos/DSC_0001.NEF
erwtensoep -a @work file --json videos/trip.mp4
```

You can inspect photo dimensions and EXIF fields, MP3 tags, and MP4 movie
and track details. The first block holds at most 1 MiB. Later metadata,
such as a movie header at the end of a video, stays unread. JSON reports
`partial: true` whenever more file data exists.

## Give a saved version another path

Use [`ln`](docs/user-manual.md#ln-source-destination) in a writable version 0
or version 1 repository. The first example links the latest version. The second
links the previous one.

```sh
erwtensoep -a @work ln notes.txt saved/current.txt
erwtensoep -a @work ln --version 2 notes.txt saved/previous.txt
```

For a specific version, pass a full `current` or `saved` entry ID from
`erwtensoep -a @work history notes.txt` to `--version`. The destination must
be a new file path. Both entries share the same blob and blocks. Later
changes or removal at one path leave the other intact.

To create several links in one transaction, save a JSON array in
`links.json` and run `erwtensoep -a @work ln --batch links.json`.

```json
[
  {"source": "notes.txt", "destination": "Work/notes.txt"},
  {"source": "notes.txt", "destination": "Work/previous.txt", "version": "2"}
]
```

If a source version is missing or a destination conflicts, the whole batch
is rejected. See [batch links](docs/user-manual.md#batch-links) for details.

## Backup and restore safety

By default, `merge` reads regular files and compares their contents as well as
their metadata. This catches same-size edits even when timestamps are preserved.
For faster metadata-only checks use `--change-detection=precise` (nanoseconds)
or `--change-detection=fast` (whole seconds). Both can miss content changes.
Existing repositories open without migration. Use the updated binary for
all writers and repairs once the repository contains same-second revisions.

`restore` verifies each file in a temporary file before publishing it. The
default `--overwrite=replace` replaces regular files and symlinks atomically.
Use `--overwrite=skip` to keep existing paths or `--overwrite=error` to stop
at the first conflict. Restore refuses to replace directories or follow
symlinks in parent directories inside the output tree.

For automated backups, check the [exit status](docs/user-manual.md#exit-status).
A partial merge returns 2 and preserves successfully archived entries.
If `merge` or `merge_repo` encounters errors, it prints the path to a
private log under `/tmp` on standard error at the end of the run, even
with `-q`. All sources in one run share that log. Successful runs and
warnings alone create no log.

## Progress and cancellation

When loading a superblock takes more than a moment, the terminal shows a
spinner and elapsed time. It shows bytes read for large indexes, then counts
records for version 0 or segments for version 1. This also works while
`cli` and `mc` start up.

Use `-q` to hide progress while keeping results, warnings and errors.
Use `--progress=json` to send one JSON event per line to standard error
and keep the command's results on standard output.

```sh
erwtensoep -a /backup/work -q merge /data/work
erwtensoep -a /backup/work --progress=json fsck -n 2>events.jsonl
```

Press Ctrl+C once to cancel an operation and allow cleanup. Published
checkpoints remain available. If the command reports an unfinished
transaction, see [recovery](#recovering-an-interrupted-write).
The [user manual](docs/user-manual.md#progress-and-cancellation) describes
event fields, exit status and what happens to interrupted writes.

## Check your configuration

Run `erwtensoep config` to validate `~/.erwtensoep.json` and inspect the
effective settings as JSON. No archive is required. S3 and Azure credentials are redacted.

```sh
erwtensoep config
erwtensoep config --check
erwtensoep config merge
erwtensoep -a @deepspace config restore
```

Use `--check` for validation alone. Naming a command shows its merged defaults
and overrides. The check covers all sections and explicit environment
references, without connecting to a cloud service or opening any repository.
See [configuration inspection](docs/user-manual.md#config-command).

To password-protect literal S3 keys, Azure account keys and SAS tokens in that file, run
`erwtensoep config encrypt`. The command leaves `$NAME` references and
other settings readable. For both encryption and unlocking,
`--config-password-file FILE` takes precedence over `ERWTENSOEP_CONFIG_PASSWORD`.
If neither is set, erwtensoep prompts in a terminal with input hidden.

For unattended backups, keep the password file outside the backup source
and restrict it to your account.

```sh
erwtensoep --config-password-file /secure/config.pass config encrypt
erwtensoep --config-password-file /secure/config.pass -a @work merge "$HOME/backup-source"
```

The separate `--password-file` flag unlocks an encrypted repository.
Local archives, repositories using environment credentials, and configuration
reports need no configuration password.
See [encrypting credentials](docs/user-manual.md#config-encrypt).

## Repository locations

Pass the location with `-a` / `--archive-dir`, or set `archive-dir` in
`~/.erwtensoep.json`.

| Repository | Location example |
| --- | --- |
| Named repository | `@deepspace` (defined in `~/.erwtensoep.json`) |
| Local directory | `./backups/work` or `file:///Volumes/S4/archive.DeepSpaceX` |
| Read-only tar | `tar:///Volumes/S4/tmp/archive.DeepSpaceX.tar` or an existing `backup.tar` |
| Read-only gzip tar | `tgz:///backups/repo.tar.gz` (requires temporary space for a full tar) |
| Read-only ZIP | `zip:///backups/repo.zip` |
| S3 | `s3://my-bucket/backups/work` |
| Azure Blob Storage | `azure://myaccount/backups/work` |
| Temporary in-memory store | `memory://` (fresh for each command) |

Bare paths default to local directories. An existing regular file with a tar
suffix keeps its tar shorthand. Use percent escapes in URLs for special
characters, such as `%23` for a literal `#`. Bare paths use the filename as typed.
[Repository URL details](docs/user-manual.md#repository-locations)

### Named repositories

Define names once under `repositories` in `~/.erwtensoep.json`. Set
`archive-dir` to a name if you want a default.

```json
{
  "archive-dir": "@deepspace",
  "repositories": {
    "deepspace": { "url": "/Volumes/S4/archive.DeepSpaceX" },
    "snapshot": { "url": "tar:///Volumes/S4/tmp/archive.DeepSpaceX.tar" },
    "offsite": { "url": "s3://my-backups/DeepSpaceX", "read-only": true }
  }
}
```

```sh
erwtensoep ls
erwtensoep -a @deepspace mc
erwtensoep compare @deepspace @snapshot
erwtensoep -a @offsite verify
```

Use names with `-a`, as sources for `merge_repo`, `migrate`, `replicate` and
`heal`, or on either side of `diff` and `compare`. Cloud repositories use settings for their
S3 bucket or Azure storage account. For a literal directory starting with `@`, use `./@name`. See
[named repositories](docs/user-manual.md#named-repositories).

## Azure Blob Storage

Create a private container first. Use `azure://account/container/prefix`
and give each repository its own prefix. With Microsoft Entra ID access to
the container, for example through an Azure CLI login, run

```sh
erwtensoep -a azure://myaccount/backups/work merge /path/to/source
erwtensoep -a azure://myaccount/backups/work verify
erwtensoep -a azure://myaccount/backups/work restore --latest -o /tmp/restored '*'
```

For an account key or SAS token, configure `azure-accounts` in
`~/.erwtensoep.json`. See [Azure setup](docs/user-manual.md#use-azure-blob-storage)
for authentication, storage tiers, replication and writer leases.

## S3-compatible storage

An `s3://bucket/prefix` archive selects S3 storage automatically. Set the
server, signing region and credentials once per bucket in `~/.erwtensoep.json`.

```json
{
  "s3-buckets": {
    "your-bucket": {
      "server": "https://s3.us-east-1.amazonaws.com",
      "region": "us-east-1",
      "credentials": {
        "access-key": "YOUR_ACCESS_KEY",
        "secret-key": "$BACKUP_SECRET"
      }
    }
  }
}
```

Use the exact bucket name as the key. All prefixes in that bucket share the
settings. Both credential fields accept literal values or a leading `$` followed
by an environment variable name. Here, export `BACKUP_SECRET` before running
erwtensoep. Omit `credentials` to use `AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY` and the optional `AWS_SESSION_TOKEN`.

```sh
erwtensoep -a s3://your-bucket/erwtensoep/work merge /path/to/source
```

The server URL is required, including for AWS. Bucket settings override
the shared `endpoint_url` and `region` defaults. Explicit `--endpoint-url`
and `--region` flags take priority. The older `s3-credentials` map still works.
Buckets must already exist. All archive commands use these settings, including
`cli`, `mc`, `stats` and `fsck`. The `compare` command looks up each bucket
independently, so the two archives can use different providers.

See [S3 setup and provider examples](docs/user-manual.md#use-s3-compatible-storage)
and the [sample S3 configuration](erwtensoep-s3.json).

## Read-only repositories and tar storage

Use `--read-only` to protect a local, S3 or Azure repository from changes:

```sh
erwtensoep --read-only -a /path/to/archive cli
erwtensoep --read-only -a /path/to/archive fsck
```

An existing `.tar` file can itself be the repository. Tar repositories are
always read-only. Both URL and filename forms work:

```sh
erwtensoep -a tar:///Volumes/S4/tmp/archive.DeepSpaceX.tar cli
erwtensoep -a /Volumes/S4/tmp/archive.DeepSpaceX.tar stats
erwtensoep -a /path/to/archive.tar restore --latest -o /path/to/output '*'
erwtensoep -a /path/to/archive.tar fsck -n
```

The tar must contain repository storage files, including the superblock and
`blocks`, `blobs`, and `entries`. Include `index/` for version 1 and
`erwtensoep.key` for encrypted repositories. Tar headers are indexed once per command, and
object contents are read directly by offset without extraction. Both current
`superblock.json.gz` and legacy `superblock.json` indexes are supported.
The `tar://` reader needs an uncompressed container. Use `tgz://` to decompress
once into a private temporary file. ZIP reads individual members on demand.
A `tar:///` URL or `--storage-backend tar` selects tar storage for
any filename. Use `--tar-prefix` to specify the enclosing directory.

On any read-only destination, `init`, `merge`, `merge_repo`, `migrate`, `ln`, `rm`, `rebuild`,
`passwd`, `prune`, `gc`, `heal`, `replicate`, mutating `recover` operations,
`snapshot create`, `snapshot delete`, `tombstone add`, `tombstone remove` and `fsck -y` fail before
opening the repository or prompting. The shell blocks `ln`, `rm` and tombstone
placement. The file manager blocks Move, Tombstone and Delete. `fsck`
automatically checks without offering repairs; restore still writes its output
to the requested destination. The storage API independently rejects writes,
deletions, and repair operations. `--read-only=false` can override configuration
for local, S3 or Azure storage, but cannot make a packed repository writable. See the
[tar repository instructions](docs/user-manual.md#use-a-tar-file-as-a-read-only-repository).

## Choosing an archive format

Use `erwtensoep -a /backup/new init` to publish an empty version 1 repository,
optionally with `--encrypt`. Ordinary reads require a published index.
A first plaintext `merge` without `init` defaults to version 0 for compatibility.
Existing repositories keep their format. Version 1 uses SHA-256 object IDs and
a segmented index.
To create one directly, use
`erwtensoep -a /backup/new merge --archive-version 1 /photos`.

To convert a repository, choose a **separate empty destination**.
Keep the original idle and retain it until you have verified the copy.

```sh
erwtensoep -a /backup/new migrate --dry-run /backup/old
erwtensoep -a /backup/new migrate --workers 4 /backup/old
erwtensoep -a /backup/new verify
erwtensoep -a /backup/new fsck -n
```

Migration checks every indexed object, even in a dry run. It preserves saved
versions and sharing. Allow space for an independent copy. Version 1 needs
an updated reader. Include `index/` when packing a repository into a tar.
See the [migration reference](docs/user-manual.md#migrate-source).

## Encrypted repositories and snapshots

To create an encrypted version 1 repository, choose an empty destination
and run the first command in a terminal. Later commands detect encryption
automatically. The repository password is separate from `config encrypt`.

```sh
erwtensoep -a /backup/private merge --encrypt /photos
erwtensoep -a /backup/private snapshot create friday
erwtensoep -a /backup/private snapshot list
erwtensoep -a /backup/private --snapshot friday ls
erwtensoep -a /backup/private --snapshot friday restore --latest -o /tmp/restore '*'
```

**Keep the password and the repository's `erwtensoep.key` header safe.**
Both are required to recover the data. Encryption protects file contents,
paths and metadata. Object IDs, sizes and repeated content remain visible.
For unattended use, supply `--password-file FILE` and store it outside
the repository and the files you back up.

To encrypt an existing version 1 repository, use `replicate --encrypt SOURCE`
to copy live versions and snapshots to a new destination. Use
`merge_repo --encrypt SOURCE` if you need only live versions. For version 0,
`migrate --encrypt SOURCE` creates an encrypted version 1 copy. Supply
`--source-password-file FILE` if the source needs a separate password.
Verify the copy before retiring the original.

Snapshots work with encrypted and plaintext version 1 repositories.
They retain every saved version in the captured generation and share the
underlying blocks. [Tombstones](#exclude-paths-permanently) remove matching versions
from every snapshot. `snapshot delete friday` releases data used only by
that snapshot. Keep an independent backup against storage failure.
See [repository encryption](docs/user-manual.md#encrypt-a-repository)
and [snapshot commands](docs/user-manual.md#snapshot-commands).

## Managing a repository

These commands use the same paths and `@name` aliases as `merge_repo`.

```sh
erwtensoep -a @work history projects/notes.txt
erwtensoep -a @work --snapshot friday diff
erwtensoep -a @work --snapshot friday export -o /tmp/friday.tar.gz
erwtensoep -a @work mount /mnt/erwtensoep
erwtensoep -a @backup replicate --dry-run @work
erwtensoep -a @work heal --dry-run @backup
erwtensoep -a @work prune --keep-last 3 --keep-snapshots 12 --dry-run
erwtensoep -a @work gc --dry-run
erwtensoep -a @work recover --list-indexes
```

`diff` compares visible trees. `compare` checks physical repository files.
`export` writes ordinary **plaintext** files in a tar. `mount` requires FUSE
or macFUSE and an empty directory. `replicate` includes snapshots and retains
destination history. Use `--encrypt` to require encryption at the destination.
`heal` checks donor objects before replacing missing or damaged data.

For encrypted repositories, `passwd --add` adds a recovery password.
`passwd` replaces all current passwords without rewriting the archived data.
Protect all historical copies of `erwtensoep.key` since older passwords can
still unlock them. See the [maintenance guide](docs/user-manual.md#repository-maintenance-and-recovery)
before pruning versions or promoting an index backup.

## Merging repositories

Use `-a` for the **destination** and pass the **source** as the argument.
A new destination inherits the source format. Existing repositories must
use the same version. Keep both repositories idle while the command runs.

```sh
erwtensoep -a /backup/main merge_repo --dry-run /backup/old
erwtensoep -a /backup/main merge_repo /backup/old
erwtensoep -a @main merge_repo @offsite
erwtensoep -a /backup/independent merge_repo --copy_blocks /backup/main
```

`merge_repo` imports missing file and symlink versions from a directory, an S3 or Azure
repository or a packed repository (tar, gzip tar or ZIP). It lists each new version on
stderr as processing begins, even when it can reuse all the file's blocks.
The final totals go to stdout.

Use `--dry-run` to preview new entries, blobs and blocks without making
changes. It shows both the compressed block size and the estimated bytes
that would pass through this machine.

Missing blocks use hard links when possible on the same filesystem and
server-side copies when possible on the same S3 service. Use `--copy_blocks`
for independent local copies of new blocks. Existing links stay in place.
Use `--verify-transfers` to read back transferred blocks before publishing
the destination index, including hard links and S3 server-side copies.
See the [repository merge reference](docs/user-manual.md#merge_repo-source).

## Parallel block processing

`merge`, `merge_repo`, `migrate` and `verify` accept `--workers N` from 1 to 64. The
default is 1. More workers can overlap compression and cloud requests at the
cost of higher memory use. Start with a small number and check throughput
on your storage.

```sh
erwtensoep -a @main merge --workers 4 ./photos
erwtensoep -a @main merge_repo --workers 4 @offsite
erwtensoep -a @main verify --workers 8
```

Set `"workers": 4` in `~/.erwtensoep.json` for all four commands or in
one command's section. An explicit flag takes precedence.

## Merging tar archives

Pass one or more `.tar`, `.tar.gz`, or `.tgz` files as merge sources to import
their contents. You can mix tar sources and directories in the same command:

```sh
erwtensoep -a /path/to/archive merge backup.tar another.tar.gz third.tgz /path/to/source
erwtensoep -a /path/to/archive merge --single_pass backup.tar.gz
```

For every explicitly named tar source, erwtensoep prints a warning on stderr:

```text
WARNING: merging files from tar archive "backup.tar"; the tar file itself will not be archived.
```

During validation and reading, stderr shows the current tar member and the
bytes scanned so far in that pass. The import lists new entries on stdout,
including hard links that reuse another member's data.

Members retain their paths inside the tar; the tar filename is not prepended.
Nothing is extracted onto the host filesystem. File contents use the normal
block sharing, compression, and saved-version rules. Modes, modification times,
and owner/group metadata come from tar headers. Symlinks retain their targets;
hard links become regular-file entries sharing their target's data.

Size limits, `--dry-run`, and regular `.erwtensoep` exclusion files inside the tar
are honored. By default the complete input is checked first, then read again
for import. Use `merge --single_pass` to read each tar and decompress gzip
only once. This stages blocks as files arrive and adds entries to the index
after validation. Exclusions still apply regardless of member order.

**With `--single_pass`, excluded data can reach the destination, including
S3 and Azure.** Erwtensoep removes unused new blocks at the end. Use the default mode
when excluded data must stay off the destination.

Unsafe member paths are rejected.
Empty directories are not stored; unsupported special members are skipped with
a warning. Only explicitly named tar sources are expanded: a tar file inside
a source directory, or inside another tar, is stored as a regular file. Local,
S3 and Azure archive destinations support tar imports. See the
[tar import task](docs/user-manual.md#import-files-from-tar-archives) for details.

## Recovering an interrupted write

Erwtensoep allows one writer at a time per repository. A competing writer
stops immediately. If a command reports an unfinished transaction, confirm
the previous writer has stopped, then run

```sh
erwtensoep -a /path/to/archive recover
erwtensoep -a /path/to/archive fsck -n
```

Plain `recover` keeps the active index. It removes staged additions if the
index was never published, or finishes pending deletions if publication succeeded.
On S3 and Azure, writers record new object keys in batches before uploading them.
Recovery can read those batches directly. It also recognizes older S3 journals,
which can require checking ownership metadata across the entire archive.

By default, `merge` and `merge_repo` finish a pending destination transaction
before importing data. To stop the merge and leave the journal for manual
recovery, use `--no-auto-recover`.

```sh
erwtensoep -a @work merge --no-auto-recover "$HOME/backup-source"
```

To disable automatic recovery for every `merge`, set `"merge": {"auto-recover": false}`
in `~/.erwtensoep.json`. Dry runs skip recovery. A failed recovery stops
the merge.

On Linux and macOS, `recover` and automatic merge recovery can release
a stale S3 claim from the same machine. The previous process must be
gone, its heartbeat at least a minute old, and its local record must
show no outstanding writes. Inspect claims without changing the archive
with `erwtensoep -a @work recover --list-locks`. See
[S3 writer claims](docs/user-manual.md#s3-writer-claims) for the checks
and manual recovery steps.

For a damaged index, `recover --list-indexes` lists available candidates.
Read the [index recovery instructions](docs/user-manual.md#inspect-or-restore-an-index) before using
`recover --restore-index`, which replaces the active index.
Use this version for all writers. Readers do not take locks, so keep the
repository idle during comparisons, restores and consistency checks.

## Checking and repairing an archive

Opening a repository validates the index, including entry IDs, paths, sizes
and references. If the index is damaged, use `fsck -n` to inspect the stored
objects without changing them. An unsupported archive version stops loading
and repair. These checks keep the version 0 archive format unchanged.

To compare two repositories, supply names, directories, packed repositories,
S3 or Azure locations in either position.

```sh
erwtensoep compare file:///path/to/archive tar:///path/to/archive.tar
erwtensoep -a /path/to/archive compare -v /path/to/other-archive
erwtensoep compare --shallow first.tar second.tar.gz
erwtensoep compare @work zip:///backups/work.zip
```

`compare` reports files only on the left, files only on the right, and
different contents, sizes, types, or symlink targets. It compares physical
files, including all blocks, blobs, entries, superblocks, backups, and unindexed
objects, without loading the index or extracting anything. Full comparison uses
SHA-256 of stored bytes. `--shallow` skips content hashing. Packed inputs
can be tar, gzip tar or ZIP files. The enclosing directory is detected automatically.
Use `--tar-prefix=.` for unwrapped contents, or `--left-tar-prefix` and
`--right-tar-prefix` for different enclosing directories. Directory records,
permissions, ownership, and timestamps are ignored. The comparison is always
read-only; use `fsck` separately for internal integrity checks. Keep both inputs
idle. For large inventories, `compare` uses temporary disk space for sorted
paths, link targets, sizes and fingerprints. File contents stay out of the
temporary files. Differences and incomplete checks exit nonzero. See the
[`compare` reference](docs/user-manual.md#compare-left-right).

```sh
erwtensoep --archive-dir /path/to/archive fsck       # Report, then ask to repair
erwtensoep --archive-dir /path/to/archive fsck -n    # Check only; never write
erwtensoep --archive-dir /path/to/archive fsck -nv   # Check only, with progress
erwtensoep --archive-dir /path/to/archive fsck -y    # Report and apply all repairs
```

`fsck` reads the superblock and independently scans stored entries, blobs, and
blocks. It fully decompresses objects to check gzip checksums and stored lengths,
validates metadata and content hashes, and checks every file-to-blob and
blob-to-block reference. It can inspect an archive whose superblock is missing,
corrupt, or too inconsistent for ordinary commands to load. Checking large
archives reads all block data; keep the archive idle throughout the check and
repair. Add `-v` (or `--verbose`) to show scan phases, completed/total object
counts, and percentage done per phase on stderr, with progress updates about
every two seconds. The initial directory scan shows `counting...` until totals
are known. The discrepancy report and repair prompt are shown regardless of
verbosity.

The report lists discrepancies and the proposed action for each. Unless `-y` is
given, repairs require a `y` or `yes` response; declining or reaching EOF makes
no changes. `-n` and `-y` cannot be combined. The command exits nonzero when
discrepancies remain unrepaired or checking/repairing fails.

Repairs use valid stored objects to rebuild the complete index:

- Corrupt entries, blobs, and blocks are removed. A blob with a missing or
  corrupt block is removed together with entries referring to it. Entries with
  missing blobs are removed too. Other versions and shared blocks remain when
  they are still valid and referenced.
- Valid entries missing from the superblock are added. A missing on-disk entry
  record is recreated from valid superblock metadata when its blob is intact;
  corrupt on-disk entry records are discarded instead.
- Blobs without surviving entries become files named `lost+found/<blob-hash>`.
  Recovery entries use mode `0600`, unknown owner/group, and the recovery time.
  A numeric suffix avoids overwriting an existing name. If `lost+found` itself
  is an archived file or symlink, the checker reports that conflict and refuses
  repair until it is resolved.
- Blocks unused by any surviving blob, invalid objects in the storage layout,
  and empty storage directories are removed. Filesystem symlinks in storage
  directories are removed as links, never followed.

Before repair, the previous index is saved as `superblock.json.gz.fsck.bak`.
The repaired superblock is replaced atomically before unusable object files are
deleted. I/O or permission errors abort checking rather than treating unreadable
objects as corrupt. Repair failures are reported, and a changed superblock
invalidates a pending repair plan.

Ordinary archive deletion also prunes empty parent directories recursively,
including empty `blocks`, `blobs`, and `entries` folders. The archive root is
preserved, and storage folders are recreated automatically when needed.

## Archive statistics

```sh
erwtensoep --archive-dir /path/to/archive stats
```

`stats` shows how sharing and compression reduce the storage needed for **all
saved regular-file versions**, including older versions:

1. **Logical file data** counts every file version's original size separately.
2. **After whole-file sharing** counts each distinct file content (blob) once.
   Identical files and unchanged contents across versions share a blob.
3. **After block sharing** counts each referenced block once. Different file
   contents can share blocks, and a single file can contain repeated blocks.
4. **Stored blocks (gzip)** measures the actual compressed block object sizes,
   including gzip headers and trailers. Local archives use file sizes without
   reading or decompressing the block contents. S3 and Azure archives with multiple
   referenced blocks use paginated listings to measure their sizes. If listing
   is unavailable, `stats` checks the individual object sizes with HEAD.

Savings are shown in bytes and percentages with the baseline named on each line.
Whole-file and additional block savings combine into the total sharing subtotal;
compression applies to the unique blocks that remain. Overall savings compares
stored blocks with logical data. Small or incompressible blocks may expand under
gzip; this is reported as an increase. Empty archives have no size ratio.

Block reuse counts include every occurrence in every saved file version.
The report separately counts blocks shared between **distinct file paths**;
repeated blocks or multiple versions of a single path alone do not qualify.
Symlinks contribute to version counts but not file-data sizes. Metadata,
superblock backups, unreferenced objects, and filesystem allocation overhead
are excluded from the storage breakdown, so it is not a total disk-usage report.
Unreferenced blobs and blocks present in the index are counted separately.

## Two-panel archive file manager

```sh
erwtensoep -a /path/to/archive mc
```

Press **Tab** to switch panels, **Enter** to open an entry, and **Backspace** to
go up. **F2** shows a file's media metadata and other versions sharing its
blob, or a directory's recursive size. **F3** views the newest version of a
text file. **F5** or **r** restores the selected file or directory to a host
directory you enter. It uses the latest versions and skips existing files.
**F6** moves or renames, **F7** places a tombstone, **F8** deletes live
versions, and **F10** quits. Each archive edit asks for confirmation.
**F7 also deletes matching versions in every snapshot and blocks future imports.**
Both panels browse the same archive. Read-only repositories support browsing,
information, text viewing and restore.
[File manager controls and examples](docs/user-manual.md#mc)

## Browsing an archive

```sh
erwtensoep --archive-dir /path/to/archive cli
```

The interactive prompt is `erwtensoep:<pwd>/`, starting at `erwtensoep:/`.
Directory listings show the latest version of each archived path and infer
directories from those paths. Empty directories and original directory metadata are not
stored. Browsing does not modify the archive or extract files onto disk.
Use `versions FILE` to list every saved version of a file in the current directory.
`ls` appends `(N versions)` to files and symlinks with more than one saved
version, for example `notes.txt (3 versions)`, including in long listings.
The `rm` command can remove individual saved versions or all versions of a path.
Use [`tombstone add`](docs/user-manual.md#tombstones-in-the-shell) to
delete a path and its descendants from every snapshot and the live archive
and prevent them from returning on the next merge.

If a file and directory share a name, the CLI, top-level `rm`, and `restore`
treat `a` as the file and `a/` as the directory; `cd a` enters the directory. Listings and Tab
completion show both. `rm -r a/` leaves the file `a` intact. A tombstone
on either `a` or `a/` covers both. Restore rejects
selections containing both a file and its descendants before writing output.
See the manual's [detailed rules and examples](docs/user-manual.md#files-and-directories-with-the-same-name).

`cat`, `more`, `du`, `restore` and `ls FILE` display the numbered version list when a
file has multiple versions and ask which one to use. Choose one number, press
Enter to skip that file, or enter `q` to cancel. Versions are ordered by saved
modification time, newest first. `du` asks about files inside directories too;
skipped files are excluded from its totals. `--latest` uses the newest versions
without asking, for example `cat --latest notes.txt` or `du --latest -sh .`.
Directory listings remain an overview of the newest versions with version counts.

In the shell, [`restore --latest photos/trip/`](docs/user-manual.md#restore-in-the-shell)
asks for a host directory. Entering `~/Downloads` restores the tree under
`~/Downloads/trip/`, including hidden files. Existing files are skipped.
Omit `--latest` to choose among saved versions before entering the destination.

Top-level `restore` uses the same chooser for each matching file or symlink;
`restore --latest -o DESTINATION PATTERN...` restores the newest versions without
asking. Top-level `ls FILE` also offers a choice, while no-argument, directory,
and pattern listings show the newest versions. Single-version files need no
selection. Choices apply only to the current command and are collected before
printing file contents or restoring files. `q` or EOF without an answer cancels
the operation; no version is silently chosen on EOF. Selection answers are not
saved in command history. `stats`, `verify`, `fsck`, and `rebuild` continue to
process the entire archive, including every saved version.

In a terminal, **Tab** completes command names and archive paths. A unique file
or command adds a trailing space; a directory adds `/` so you can continue into
it. For multiple matches, Tab extends their shared prefix or lists the choices.
Completion handles quoted/escaped names, relative and absolute paths, and
symlinked directories. `cd` offers directories only; hidden names require a dot.

**Up/Down** browse the last 100 commands across CLI sessions. Down past the
newest command restores the line you were typing. Recalled commands are editable
with Left/Right, Backspace, and the usual terminal editing keys. Blank lines and
consecutive duplicates are omitted. Interactive commands are saved as they are
entered in `~/.erwtensoep_history`, shared across archives, with owner-only file
permissions. The file contains a JSON array of commands, oldest first. New
commands from overlapping sessions are merged when saving; the file is replaced
atomically and limited to 100 entries. A sibling `.erwtensoep_history.lock` file
coordinates writes. Delete the history file while CLI sessions are closed to
clear saved history.

History-file errors produce a warning while in-memory history remains usable;
pending commands are retried on the next command and on exit. Piped input uses
plain command lines without interactive editing and is not recorded in history.

```text
erwtensoep:/ ls -lah
erwtensoep:/ cd "my documents"
erwtensoep:/my documents/ ls -R
erwtensoep:/my documents/ versions notes.txt
erwtensoep:/my documents/ cat -n notes.txt
erwtensoep:/my documents/ more -n 20 notes.txt
erwtensoep:/my documents/ du -sh .
erwtensoep:/my documents/ cd -
erwtensoep:/ exit
```

| Command | Supported options |
| --- | --- |
| `cd [DIR]` | No argument goes to `/`; `-` returns to the previous directory; `-L` keeps logical paths (default), `-P` resolves symlinks. |
| `pwd` | `-L` prints the logical path (default); `-P` prints the resolved path. |
| `ls [PATH...]` | `--latest` skips version selection for file operands; `-a` includes hidden entries and `.`/`..`; `-A` includes only hidden entries; `-l` shows metadata; `-h` formats sizes; `-R` recurses; `-d` lists directories themselves; `-F` marks entry types; `-t` sorts newest first; `-S` sorts largest first; `-r` reverses sorting; `-1` lists one entry per line (default). |
| `versions FILE` | List all saved versions, newest modification time first, with entry ID, time, size, permissions, and path (including symlink targets). `-h` formats sizes; `-r` shows oldest first. |
| `file PATH` | Inspect media metadata in the first block. `--json` prints one JSON object. |
| `restore PATH` | Enter a host directory to restore one file, symlink or directory tree. Use `--latest` to skip version selection. |
| `ln SOURCE DESTINATION` | Link the latest regular-file version to a new path. Use `-v` or `--version` with a full ID or a number counting from 1, newest first. |
| `ln --batch FILE` | Create all links in a local JSON file in one transaction. Paths in the file start at the archive root. |
| `cat FILE...` | `--latest` reads the newest versions without asking; `-n` numbers lines; `-b` numbers nonempty lines; `-s` squeezes repeated empty lines; `-E` marks line endings; `-T` shows tabs. |
| `more FILE...` | `--latest` reads the newest versions without asking; `-n N` or `-N` sets page length; `+N` starts at line N; `-s` squeezes repeated empty lines. Space advances a page, Enter advances a line, and `q` stops. Input or output redirected away from a terminal disables paging. |
| `du [PATH...]` | `--latest` counts the newest versions without asking; `-s` summarizes; `-a` includes individual files; `-h` formats sizes; `-b` uses bytes; `-k` uses KiB (default); `-m` uses MiB; `-c` prints a grand total; `-d N` / `--max-depth N` limits displayed depth. |
| `rm PATH...` | Choose from a numbered list for files with multiple versions. `--all-versions` selects all; `-r` / `-R` / `--recursive` includes directory contents; `-f` / `--force` ignores missing paths and removes all versions without prompts; `-i` / `--interactive` also confirms single-version or `--all-versions` removals; `-v` / `--verbose` lists removals. The last `-f` or `-i` wins. |
| `tombstone [add] PATH...` | Preview with `--dry-run`. Confirm once for all selected paths or use `-y` to skip confirmation. |
| `tombstone list` | List blocked paths from the archive root. |
| `help [COMMAND]` | List shell commands or show one command's options. |
| `exit`, `quit` | Leave the archive shell. EOF also ends the session. |

Use `COMMAND --help` for details and long option names. Short flags can be
combined, and `--` ends options for filenames beginning with `-`. Command
errors return to the prompt. See the [interactive command reference](docs/user-manual.md#interactive-command-reference).

Relative paths, absolute paths, `.` and `..` all refer to the archive. Symbolic
links are resolved inside the archive, including links with absolute targets.
Quotes and backslash escapes support names containing spaces. Unquoted `*`, `?`,
and `[...]` expand against archive entries; hidden names require a leading dot.
Pipes, redirection, variable expansion, and host shell commands are not supported.

`du` reports the logical, uncompressed size of the selected file versions,
including hidden files. It counts each archived pathname separately even when contents are shared,
counts symlink metadata without following the target, and assigns zero bytes to
inferred directories. Numeric units round up after summing a directory's bytes.
It does not measure the archive's compressed storage size.

For paths with multiple saved versions, `rm` displays a numbered table with
version IDs, modification times, sizes, and permissions, newest first. Enter
numbers such as `1,3`, a range such as `2-4`, or `all`. Enter alone skips the
path; `q` or EOF without an answer cancels the command before any deletions.
Choices are collected for all paths before the archive is changed.

`rm --all-versions PATH...` selects every version without the version chooser.
`rm -f PATH...` also removes every version and never prompts. Single-version
paths are removed immediately unless `-i` is specified. With `-i`, selecting
versions is itself confirmation; single-version paths and `--all-versions`
removals get a yes/no prompt. The top-level `erwtensoep rm` uses the same version
chooser, then asks for final confirmation of the selection; it also accepts
`--all-versions`. Top-level `rm a` selects only the file when it exists;
`rm a/` selects descendants while preserving that file, without needing `-r`.
Use `rm a a/` to select both. If there is no exact file or symlink, a bare name
selects directory contents. See the manual's
[top-level removal examples](docs/user-manual.md#removing-a-collision-with-top-level-rm).

Interactive `rm` accepts relative or
absolute archive paths, quotes, globs, and `--` for names beginning with `-`.
Directories require `-r` or `-R`, which includes hidden descendants. Symlinks are
removed themselves; recursive deletion does not follow symlinks within a
directory. Intermediate symlinks in a path such as `link/file.txt` resolve inside
the archive. A final symlink with a trailing slash is rejected; omit the slash
to remove the link. Tab completion for `rm` leaves symlinks without a slash.

The archive root and operands ending in `.` or `..` cannot be removed, even with
`-f`. Shared contents and blocks remain stored while another saved file needs
them. Listings and completion refresh after deletion; if the current inferred
directory disappears, the prompt moves to its nearest surviving ancestor.
If the newest version is removed, directory browsing and `--latest` operations
use the newest remaining version. Other file operations still offer a choice
when multiple versions remain. A path disappears only when its last saved
version is removed.
Confirmation answers are not added to command history. Source files on the host
filesystem are unaffected.

The usual `--archive-dir` / `-a`, `--storage-backend`, and `~/.erwtensoep.json`
configuration apply. A `cli` section can provide command-specific configuration.
