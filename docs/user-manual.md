# erwtensoep user manual

[README](../README.md) · [Technical manual](technical-manual.md) · [Changes](../CHANGES.md)

Erwtensoep stores versioned backups in a directory, on S3 or in Azure Blob Storage. It shares
identical file contents and data blocks across versions and compresses stored
objects with gzip. You can also browse and restore a read-only repository
packed as a tar, gzip tar or ZIP file.

## Contents

- [Build and run](#build-and-run)
  - [Global options](#global-options)
- [Subcommand reference](#subcommand-reference)
  - [Codex plugin and MCP server](#mcp)
- [Interactive command reference](#interactive-command-reference)
- [Repository locations](#repository-locations)
  - [Named repositories](#named-repositories)
- [Understand archive paths and versions](#understand-archive-paths-and-versions)
- [Files and directories with the same name](#files-and-directories-with-the-same-name)
- [Common tasks](#common-tasks)
  - [Encrypt a repository](#encrypt-a-repository)
  - [Snapshot commands](#snapshot-commands)
  - [Tombstone commands](#tombstone-commands)
- [Exit status](#exit-status)
- [Configuration](#configuration)
- [Troubleshooting](#troubleshooting)

## Build and run

From the repository, with a Go toolchain compatible with [go.mod](../go.mod):

```sh
make build
./bin/erwtensoep --help
```

Without `make`, use `go build -o bin/erwtensoep ./cmd`. The module declares Go
1.23.2. The implementation uses Unix filesystem and terminal facilities; macOS
and Linux are the intended environments.

The examples below use `erwtensoep`, assuming the binary is on your `PATH`.
Otherwise replace it with `./bin/erwtensoep` from the repository directory.

### Global options

Use `-a` to select a repository or set a default in [configuration](#configuration).

```text
erwtensoep [GLOBAL OPTIONS] SUBCOMMAND [OPTIONS] [ARGUMENTS...]
```

| Global option | Meaning |
| --- | --- |
| `-a`, `--archive-dir LOCATION` | Repository `@name`, URL or bare path. Supply it here or in configuration for archive operations. |
| `--storage-backend NAME` | `auto` selects storage from the location. Also accepts `local`, `tar`, `zip`, `tgz`, `s3`, `azure` and `memory`. See the selection rules below. |
| `--read-only` | Treat any repository as read-only. Write commands fail before repository access; interactive removal and repairs are also denied. Packed repositories are always read-only. |
| `--index-cache-bytes N` | Compressed segment cache per query or snapshot walk. Default 32 MiB, `0` uses the default and `-1` disables caching. |
| `--password-file FILE` | Read the repository password from this file when needed. See [repository encryption](#encrypt-a-repository). |
| `--config-password-file FILE` | Read the [configuration password](#config-encrypt) for encrypted S3 or Azure credentials. Takes precedence over `ERWTENSOEP_CONFIG_PASSWORD`. |
| `--snapshot NAME` | Read a [saved version 1 generation](#snapshot-commands) with `ls`, `file`, `stats`, `restore`, `verify`, `cli`, `mc`, `diff`, `export` or `mount`. |
| `-q`, `--quiet` | Suppress progress and timings. Keep results, warnings and errors. |
| `--progress MODE` | Choose `auto` (default), `quiet` or `json`. See [progress and cancellation](#progress-and-cancellation). |
| `--tar-prefix PREFIX` | Enclosing directory inside a tar, gzip tar or ZIP repository. By default the first member determines the prefix. Use `.` to disable prefix removal. |
| `--endpoint-url URL`, `--endpoint_url URL` | Override the configured S3 server. Every S3 bucket needs a service endpoint, including AWS buckets. |
| `--region REGION` | Override the configured signing region. Without a configured region, S3 uses `AWS_REGION`, then `AWS_DEFAULT_REGION`, then `us-east-1`. |
| `-h`, `--help` | Help for the selected command. |

Use `erwtensoep --help` or `erwtensoep COMMAND --help` to
[read help](#help-command) without selecting a repository. Inside `cli`,
use `help COMMAND` or `COMMAND --help`. Some shell commands use `-h`
for human-readable sizes.

## Repository locations

Use a repository address for `-a` or the `archive-dir` setting. The same
addresses work as the source of `merge_repo`, `migrate`, `replicate` or
`heal`, and for either side of `diff` or `compare`. Use persistent storage
for `compare`. The examples below use [names](#named-repositories) such as
`@work` and `@backup` as placeholders for your repositories.

| Backend | URL example | Meaning |
| --- | --- | --- |
| Local | `file:///Volumes/S4/archive.DeepSpaceX` | Directory on this machine |
| Tar | `tar:///Volumes/S4/tmp/archive.DeepSpaceX.tar` | Read-only repository in a tar file, with any filename suffix |
| Gzip tar | `tgz:///backup/repo.tar.gz` | Read-only, spools the decompressed tar to temporary storage |
| ZIP | `zip:///backup/repo.zip` | Read-only, reads individual members directly |
| [Azure Blob Storage](#use-azure-blob-storage) | `azure://myaccount/backups/work` | Repository in an existing container. The prefix is optional. |
| S3 | `s3://my-bucket/backups/work` | Repository under a bucket prefix. Supply the service endpoint separately. |
| Memory | `memory://` | Fresh temporary store for this command. Its contents disappear when the command exits. |

**Bare paths** can be relative or absolute and default to local directories.
An existing regular file ending in `.tar`, `.tar.gz`, or `.tgz` selects tar
storage. Use `tgz://` explicitly for compressed repositories. A directory or missing
path named `backup.tar` follows the normal directory rules. For compatibility,
`compare` also accepts bare regular files with other suffixes as tar inputs and
can stream gzip-compressed tars.

**URL paths** in `file:///`, `tar:///`, `tgz:///` and `zip:///` are absolute. The empty host and
`localhost` refer to this machine. Use `%20` for a space, `%23` for a literal
`#`, `%3F` for `?`, and `%25` for `%`. For example,
`file:///Volumes/S4/My%20Archive` and the quoted bare path
`'/Volumes/S4/My Archive'` select the same directory. Bare paths are used
literally. Prefix a relative name such as `file:notes` with `./` to distinguish
it from a URL scheme. Repository URLs take no username, password, query, or fragment.
Use `--tar-prefix` to select an enclosing directory in a packed repository.
For S3, [configure each bucket](#configure-s3-by-bucket) or supply
`--endpoint-url` and `--region`.

The default `auto` and the older `local` backend setting both honor the URL.
An explicit `tar`, `tgz`, `zip`, `s3`, `azure` or `memory` selector must agree with the URL.
Merge source operands and restore output directories keep their ordinary
filesystem path syntax.

### Named repositories

Give frequently used repositories names in the top-level `repositories`
object of `~/.erwtensoep.json`. Write the name without `@` when defining
it and with `@` when selecting it. Each `url` accepts a repository URL or
bare path. Relative paths start in the directory where you run erwtensoep.

```json
{
  "repositories": {
    "deepspace": { "url": "/Volumes/S4/archive.DeepSpaceX" },
    "snapshot": { "url": "tar:///Volumes/S4/tmp/archive.DeepSpaceX.tar" },
    "offsite": { "url": "s3://my-backups/DeepSpaceX", "read-only": true }
  },
  "archive-dir": "@deepspace",
  "cli": { "archive-dir": "@snapshot" }
}
```

Here `erwtensoep ls` uses the local directory and `erwtensoep cli` opens
the tar. An explicit `-a` overrides either default. With one operand,
`compare` uses the selected default for its left side. With two operands,
it looks up each side independently and reports the resolved locations.

```sh
erwtensoep -a @deepspace mc
erwtensoep -a @snapshot restore --latest -o /tmp/restore '*'
erwtensoep compare @snapshot
erwtensoep compare @deepspace @offsite
```

For S3, configure the [bucket's connection settings](#configure-s3-by-bucket)
using its actual bucket name, here `my-backups`. For Azure, use the storage
account name in [`azure-accounts`](#use-azure-blob-storage). A name can add
[read-only protection](#protect-a-repository-with-read-only-mode) with
`"read-only": true`. This applies when you use that name. It does not
change permissions on the underlying directory, bucket or container. An explicit
`--read-only=false` can override this setting on writable backends.
Packed repositories always remain read-only.

Names are case-sensitive. Each must point directly to a URL or path.
An unknown name, a missing `url` or a reference to another name fails
before the repository opens. To use a literal repository path that starts
with `@`, prefix it with `./`, as in `-a ./@work`. Merge sources, file names
inside an archive and restore destinations always treat `@` literally.

## Understand archive paths and versions

The archive location contains erwtensoep's storage objects. Its physical
directory layout, tar members, or cloud object keys are separate from the file paths displayed
when browsing.

Merging `/home/alice/work` stores `/home/alice/work/documents/notes.txt` as
`documents/notes.txt`. The source directory's own name is not prepended. Merging
several source directories places their contents in the same archive namespace;
matching relative paths become versions of the same path. To retain a parent
directory name, merge its parent, or use a separate archive for each source.

Explicit `.tar`, `.tar.gz`, and `.tgz` sources contribute their member paths,
also without a source filename prefix. A member named `./documents/notes.txt`
becomes `documents/notes.txt`. Sources share the same archive namespace, so
matching paths from different tar files can add versions of the same file.

Regular files and symbolic links are stored. Directories are inferred from file
paths, so empty directories and original directory metadata are absent. Sockets,
pipes, and device files are skipped. Hard links are stored as file entries and
may share data, but are not restored as hard links.

Merge adds versions and keeps older ones even if you delete a source file.
By default, it rereads regular files and compares both metadata and contents.
See [change detection](#change-detection) for faster metadata-only modes.

Directory browsing shows the version with the greatest saved modification
time, not the time of the merge. `cat`, `more`, `du`, `restore`, and `ls` with
explicit file operands offer a numbered list when a file has multiple versions.
Choose one number, Enter to skip the file, or `q` to cancel the command. Versions
are sorted newest first. For equal modification times, a version marked
current takes priority, followed by the highest revision and then the highest
version ID.
Use `--latest` on these commands to use the newest versions without prompting.
Single-version files need no selection. Choices last only for that command;
`versions FILE` displays all saved metadata without making a choice.
[`ln`](#ln-source-destination) links the latest version without prompting.
Use `--version` to select a different version by ID or number.

All choices are collected before printing file contents or restoring files.
Cancellation or EOF without an answer abandons the whole operation. Invalid
choices prompt again. Selection answers are not stored in command history.
`rm` additionally accepts multiple versions or `all`. Directory listings and
top-level pattern listings remain overviews of newest versions. Inside the CLI,
globs expand to individual operands, so `ls *.txt` offers choices for matching
files. Archive-wide `stats`, `verify`,
`fsck`, and `rebuild` include every saved version and do not ask for selections.

Keep an archive idle while checking or restoring it. Erwtensoep takes an
exclusive lock for each write. A competing writer stops immediately. Reopen
the archive if another writer changed its index. Use the same updated
version for every writer, including interactive sessions.

## Files and directories with the same name

For browsing, `rm` and `restore`, **`a` selects the file and `a/` selects
the directory and its contents.** A bare name falls back to a directory
when no file or symlink has that exact path. `cd` always requests a directory.
**A [tombstone](#tombstone-commands) on either name covers both** and
removes all matching versions from every named snapshot too.

This situation is valid in an archive. One backup might contain a file named
`a`, while another contains `a/child.txt`. Since merges retain older entries,
both remain accessible. It can also happen when merging different source
directories or tar archives into the same archive. The directory is inferred
from `a/child.txt`; it is not another saved version of the file `a`.

### How to select the object you want

Suppose the archive contains `a` with two saved versions and `a/child.txt`.
A CLI listing of their parent displays both, even without `ls -F`:

```text
a (2 versions)
a/
```

| Interactive command | What it selects |
| --- | --- |
| `ls a` | The file `a`; asks which file version to display. |
| `ls a/` | The directory's contents, such as `child.txt`. |
| `ls -d a/` | The directory itself. |
| `cat a` or `more a` | A saved version of the file `a`. |
| `cat a/` or `more a/` | An error: the operand is a directory. |
| `versions a` | All saved versions of the file `a`. |
| `versions a/` | An error: directories have no saved file versions of their own. |
| `du a` | The size of one selected version of the file `a`. |
| `du a/` | The sum of selected file sizes below `a/`, excluding the file `a`. |
| `cd a` or `cd a/` | Enter the directory `a/`. |
| `rm a` | Remove selected versions of the file `a`; keep `a/child.txt`. |
| `rm -r a` | Also selects only the file `a`; `-r` does not change name resolution. |
| `rm -r a/` | Remove selected versions below `a/`; keep every version of the file `a`. |
| `tombstone add a` or `tombstone add a/` | Delete all versions of `a` and its descendants from the live archive and all snapshots, then block future imports. |

**The trailing slash selects the object before any version question is asked.**
For example, `cat a/` never asks about versions of the file `a`, and
`rm -r a/` never offers those versions for deletion. `--latest`,
`--all-versions`, and `-f` do not change which object the name selects.

These rules apply at every level: `parent/a` selects the file, `parent/a/`
selects the directory, and `parent/a/child.txt` traverses the directory. Relative
and absolute CLI paths follow the same rules. `.` and `..` refer to directories.
Removing the last descendant makes the inferred directory disappear, while a
same-named file can remain. Removing the last file version leaves a same-named
directory accessible, and the bare name then falls back to that directory.

Tab completion offers both `a` and `a/`; `cd` completion offers the directory.
CLI globs also preserve the distinction: `ls a*` can expand to both `a` and
`a/`, while `ls a*/` selects directories only. Consequently, `rm -r a*` can
select both the file and the directory. Use explicit operands when you intend
to select only one. Colliding directories carry `/` in listings and `du` output;
`ls -F` marks all directories, including those without a naming collision.

A saved symlink counts as a file entry for these rules. Commands that normally
follow symlinks still follow the selected link. When a symlink `a` and an
inferred directory `a/` coexist, `a/` chooses that inferred directory.
`rm a` removes the symlink itself; `rm -r a/` removes the inferred directory's
descendants. In the interactive CLI, when no inferred directory exists at the
link's name, `rm a/` rejects the trailing slash rather than deleting through
the final symlink. Top-level `rm a/` instead reports no matching entries in
that case. Neither removal command follows the final symlink to delete its target.

### Restoring a collision

Choose one object per destination:

```sh
# Restore the file as restored-file/a.
erwtensoep -a "$HOME/archives/work" restore -o "$HOME/restored-file" a

# Restore descendants such as restored-directory/a/child.txt.
erwtensoep -a "$HOME/archives/work" restore -o "$HOME/restored-directory" a/
```

The same version chooser applies after resolving the requested object;
`--latest` skips that chooser without changing the file/directory rule.
An ordinary output filesystem cannot hold both a file `a` and a directory `a`
at the same location. If the selection contains both, restore reports a
`restore path conflict` **before asking for versions or creating, replacing,
or deleting any output files**. This also applies to symlinks and to nested
collisions found while selecting a larger directory.

For example, these selections conflict when the named entries exist:

```sh
erwtensoep -a ARCHIVE restore -o OUTPUT a a/
erwtensoep -a ARCHIVE restore -o OUTPUT parent/
erwtensoep -a ARCHIVE restore -o OUTPUT 'parent/*' 'parent/a/*'
```

The second and third examples conflict if both `parent/a` and
`parent/a/child.txt` are selected. A trailing slash excludes the file at the
operand's own path; it does not discard conflicting files deeper in the tree.
Narrow the selection, or restore the file and directory into separate output
directories as shown above. Repeating the same file operand is harmless.
`--latest` does not override a conflict. Restore refuses to replace an
existing directory with a file, even in a separate run. Top-level restore globs match whole archive paths; `*` does
not cross `/`, and globs should be quoted in your host shell.

### Removing a collision with top-level `rm`

Top-level `erwtensoep rm` follows the same file/directory selection rules:

```sh
# Select only versions of the file a; keep all entries below a/.
erwtensoep -a ARCHIVE rm a

# Select only versions below a/; keep every version of the file a.
erwtensoep -a ARCHIVE rm a/

# Explicitly select both the file and all descendants.
erwtensoep -a ARCHIVE rm a a/
```

No `-r` flag is needed or accepted by top-level `rm`. Each command offers
version selection for the selected files, prints a removal summary, and then
asks `Proceed with removal? [y/N]:`. `--all-versions` skips the version chooser
but still requires final confirmation and does not broaden the path selection.
In particular, `rm --all-versions a` preserves all descendants while a file or
symlink named `a` exists.

A bare name selects descendants only if no file or symlink has that exact name.
This means that after removing the last version of the file `a`, a later
`rm a` selects the remaining directory contents. Repeating an operand within
one command does not change its selection or prompt twice.

Top-level globs match whole archive-relative paths, and `*` does not cross `/`.
Quote them in your host shell. For example, `rm 'a*'` can select the file `a`
but does not select `a/child.txt`; `rm 'a/*'` selects matching direct children.
Use `a/` for all descendants, including hidden files and deeper paths.
A larger directory operand includes all entries below it, including nested
file/directory collisions. Unlike restore, removal allows a file and its
descendants to be selected together. Symlink entries are selected as files;
top-level pattern matching never follows their targets.

## Common tasks

### Create an archive and add files

Suppose your source contains `documents/`, `photos/`, and `README.txt`:

```sh
erwtensoep -a "$HOME/archives/work" init
erwtensoep -a "$HOME/archives/work" merge "$HOME/backup-source"
erwtensoep -a "$HOME/archives/work" ls
```

Keep the repository outside the source tree. [`init`](#init) creates the
directory if needed and writes an empty version 1 index. This enables
[snapshots](#snapshot-commands). A first plaintext `merge` without `init`
defaults to version 0.

When writing to a missing local destination, `merge`, `merge_repo`, `migrate`
and `replicate` offer to create it. Answer `y` or `yes` to proceed. Read-only
operations, `fsck` and `recover` require existing storage.

Run the same merge again to add changed or new files:

```sh
erwtensoep -a "$HOME/archives/work" merge "$HOME/backup-source"
```

The result reports changes and processing errors. A partial merge saves
completed files and exits with status 2. An unreadable file, unreadable
directory or unreadable exclusion file counts as a failure. If erwtensoep
cannot read the exclusion rules it skips that directory and its descendants.

On the first error, `merge` or `merge_repo` creates a private log such as
`/tmp/erwtensoep-merge-123456789.log`. All sources in the same command share
one log. It records failed paths and reasons, including errors that stop
the merge. The usual diagnostics still appear on standard error, followed
by the log path at the end, even with `--quiet`. Successful runs and
warnings alone create no log. This also applies to `--dry-run`.

The log is a plain text file with owner-only permissions, even for an
encrypted repository. It can contain private file names. Remove it when
you are finished or save a copy before the system cleans up `/tmp`.

### Change detection

```sh
erwtensoep -a "$HOME/archives/work" merge --change-detection=precise "$HOME/backup-source"
```

| Mode | How a regular file matches a saved version |
| --- | --- |
| `content` (default) | Match the full modification time, other metadata and the blob ID calculated from the file contents. This rereads unchanged files. |
| `precise` | Match metadata including the modification time down to nanoseconds. Preserving that timestamp can hide a same-size edit. |
| `fast` | Match metadata using whole seconds, as in earlier releases. Two same-size edits within one second can appear identical. |

All three modes check the path, size, permissions, owner and group. A tar
may record timestamps only to whole seconds. Use `content` to detect edits
even in that case. Tar streams still have to be consumed in metadata modes,
and single-pass imports can stage data before the final selection.

Existing versions keep their IDs. New versions that share the old metadata
ID or have identical timestamps can carry an additional revision number.
Use the updated program for all writers, verification and repair tools on
repositories with these versions. Older releases cannot validate revised
entry IDs. No conversion of existing files is needed.

### Progress and cancellation

When standard error is a terminal, a slow superblock load displays a spinner
and elapsed time. This includes startup in `cli` and `mc`. The line clears
when loading ends. Fast loads finish without displaying it.

For large superblocks, the indicator shows bytes read. Once the loader knows
how much work remains, it shows a count and percentage. Version 0 counts
blocks, blobs and file paths. Version 1 counts data segments in the selected
view. Segments can differ in size, so halfway through the segments can take
more or less than half the total time. Commands that only need the version 1
manifest skip the full segment count.

By default each command uses its usual terminal output. To keep only results
and diagnostics, use `-q` or `--progress=quiet`. For automation, save JSON
progress separately from the command's results.

```sh
erwtensoep -a @work --progress=json merge /data/work 2>merge.jsonl
erwtensoep --progress=json compare @work @replica >differences.txt 2>check.jsonl
```

Choose one progress mode per invocation. JSON mode emits one object per
line on standard error, including progress normally shown only with `-v`.
The ordinary result or summary remains on standard output. The flag does
not answer prompts. Use the usual noninteractive options when scripting.
For example, `fsck -n` always checks without applying repairs.

A typical block update looks like this.

```json
{"operation":"merge","phase":"read","path":"photos/sky.jpg","blocks":1,"bytes":1048576,"total":1800000}
```

- `operation` identifies the command and `phase` identifies the current step.
  The optional `path`, `section` and `version` identify the item being processed.
- `bytes` counts bytes in the current phase. A merge `read` event counts
  bytes within one file. A tar scan counts uncompressed stream bytes.
  A successful merge `complete` event reports new entries, blobs and blocks
  for that source and uncompressed bytes written, including descriptors.
- `count` and `total` describe progress within a phase. A total of `-1`
  means the total is still unknown. Zero-valued fields can be omitted.
  Elapsed times use nanoseconds. `dry_run` marks previews.
- For `load_index`, the `read` section reports bytes read from the root
  index. The `records` or `segments` section reports completed units and
  their total. The `end` section closes the indicator even on failure.
- `level` and `detail` carry diagnostics. A `published` event confirms an
  index generation. A final `finished` or `error` event reports command
  completion. Always check the process exit status. Logs can contain private
  file names, link targets and exclusion rules.
- When a merge writes an error log, an `error_log` event gives its `path`
  just before the final `error` event. A `warning` level on `error_log`
  means the log could not be created or may be incomplete.

Ctrl+C or SIGTERM requests cancellation, including an in-flight S3 or Azure request.
Wait for cleanup to finish. A second signal can terminate the process
immediately. In the interactive shell and `mc`, the terminal's normal
keyboard controls still apply.

A canceled merge rolls back additions since the last committed checkpoint.
Earlier sources and published checkpoints remain. A single-pass tar and
`merge_repo` each publish only once. An interrupted restore keeps files
already restored and removes the current temporary file. If cancellation
arrives after index publication, the change remains committed. When
erwtensoep reports unfinished cleanup, use [`recover`](#recover) after
the writer has stopped.

### Exit status

| Code | Meaning |
| --- | --- |
| 0 | Success, including an unchanged merge or an explicitly skipped restore. |
| 1 | Fatal error, such as an invalid option, missing input or failed final index save. |
| 2 | Incomplete operation. A merge reported processing errors, or a merge or restore failed after completing earlier work. |
| 3 | `diff` or `compare` found differences, `verify` found integrity issues or `fsck` left discrepancies unrepaired. |
| 130 | Archive command canceled by Ctrl+C or SIGTERM. |

Check the exit status even if some files were saved. A failed final index
save takes precedence over a partial result.

### Encrypt a repository

For a new archive, use an empty destination. Run the first command in a
terminal and enter a strong repository password twice. Each later command
detects the encryption header and asks once when it opens the repository.

```sh
erwtensoep -a /backup/private merge --encrypt /photos
erwtensoep -a /backup/private verify
erwtensoep -a /backup/private merge /photos
```

**Save the password in a password manager and keep a backup of the whole
repository, including `erwtensoep.key`.** Losing either the password or
that header can leave the data permanently unreadable. Never replace the
header with one from another repository. A failed first import can leave
the header in place. Retry with the same password after any required
[recovery](#recover).

Encryption covers file contents, path names, symlink targets, metadata,
snapshot names, index backups and the transaction journal. Storage providers
can still see object identifiers, sizes, counts, timing and equality of
content. An observer can test guesses about predictable content using the
object identifiers. Keep backups against deletion or rollback. Protect
restored files, terminal output, progress logs and shell history separately.

Use `--encrypt` with `init`, `merge`, `migrate`, `replicate` or `merge_repo` to require an
encrypted destination. An existing plaintext archive will be refused.
To convert one, choose **one** of these commands with a separate empty
destination. Keep the original idle throughout the copy.

```sh
# Convert version 0 to encrypted version 1.
erwtensoep -a /backup/private migrate --encrypt /backup/old-v0

# Copy the live versions of a version 1 archive.
erwtensoep -a /backup/private merge_repo --encrypt /backup/old-v1
```

Run `verify`, `fsck -n` and a trial restore before retiring the original.
`merge_repo` preserves the source format and imports only the versions in
the live index. Use `replicate` to copy named snapshots as well.
A new destination is plaintext unless you specify `--encrypt`, even if the
source is encrypted. An encrypted source or destination requires direct
transfer of missing blocks through the client. A dry run reads any existing
encrypted repositories but skips creating a header or choosing a new password.

For unattended use, keep the password file outside the repository and the
source tree, restrict it to your account and use `--password-file FILE`.
The file can contain up to 64 KiB. A final LF or CRLF is removed. Empty
passwords are refused. Without a password file, the command requires a
terminal when it needs a password. It never takes the password from a pipe.
For `merge_repo`, `migrate`, `diff`, `replicate` and `heal`,
`--source-password-file FILE` overrides
`--password-file` for the source only.

```sh
erwtensoep -a @private --password-file /secure/archive.pass verify
erwtensoep -a @new --password-file /secure/new.pass merge_repo --encrypt \
  --source-password-file /secure/old.pass @private
```

These options are independent of [cloud credential encryption](#config-encrypt).
An encrypted S3 or Azure repository can require both passwords.

### Use S3-compatible storage

Create a bucket with your provider first, then choose a dedicated archive
prefix, such as `s3://my-backups/erwtensoep/work`. A prefix does not need to
exist in advance; erwtensoep creates objects as it writes the archive. A trailing
slash is optional. `s3://my-backups` uses the bucket root, but separate prefixes
make it easier to keep archives apart. Empty internal path components and `.`
or `..` components are rejected rather than normalized to a different archive.

#### Configure S3 by bucket

In `~/.erwtensoep.json`, use the exact bucket name as the key under
`s3-buckets`. All prefixes in that bucket share its settings. For example,
both `s3://my-backups/work` and `s3://my-backups/photos` use the first entry.

```json
{
  "s3-buckets": {
    "my-backups": {
      "server": "https://s3.us-east-1.amazonaws.com",
      "region": "us-east-1",
      "credentials": {
        "access-key": "BACKUP_ACCESS_KEY_ID",
        "secret-key": "$BACKUP_SECRET"
      }
    },
    "second-bucket": {
      "server": "https://s3.us-west-004.backblazeb2.com",
      "region": "us-west-004",
      "credentials": {
        "access-key": "SECOND_ACCESS_KEY_ID",
        "secret-key": "REPLACE_WITH_LITERAL_SECRET"
      }
    }
  }
}
```

Replace the example values with your provider's credentials. The first
entry reads the secret from the exported `BACKUP_SECRET` variable. The
second stores the secret directly in the JSON file. Restrict access with
`chmod 600 ~/.erwtensoep.json`. Run [`erwtensoep config encrypt`](#config-encrypt)
to password-protect the literal keys in both entries.

You can now use each archive URL on its own, including when comparing two
providers.

```sh
erwtensoep -a s3://my-backups/work ls
erwtensoep compare s3://my-backups/work s3://second-bucket/work
```

Both credential fields accept a literal string or `$NAME`. Only a dollar sign in the
first position triggers a lookup. Erwtensoep uses the entire remainder as
the variable name and reads its value once. To use a secret that starts
with a dollar sign, put that secret in the referenced environment variable.
If you include `credentials`, supply both keys. An empty key or a missing or
empty variable stops the command before it contacts that bucket. Only the
selected buckets need their variables set.

You can set just the fields that differ between buckets. For each connection,
erwtensoep uses the first available setting in this order.

1. Explicit `--endpoint-url` and `--region` flags. In `compare`, the corresponding
   `--right-endpoint-url` and `--right-region` flags take priority for the right input.
2. The bucket's `server` and `region` in `s3-buckets`.
3. Shared `endpoint_url` and `region` settings in the JSON file.

The server URL is required. If the region is still unspecified, the
[region defaults](#set-the-service-endpoint-and-region) apply.
A command section such as `compare` can override just one bucket setting.
For example, changing its `region` preserves its server and credentials.
An override of `credentials` replaces both keys together.

Existing `s3-credentials` entries still work. If both formats supply
credentials in the same section, `s3-buckets` takes precedence. To migrate,
enter the bucket's key pair in the `credentials` object shown above and
remove the old entry. Encrypted values are tied to their original location.
Supply the original keys or environment references in the new location
and run [`config encrypt`](#config-encrypt) again for any literal keys.

#### Use default credentials

For buckets without a configured credential pair, erwtensoep reads the
standard AWS environment variables. This also works with a bucket that
specifies only a server or region.

```sh
export AWS_ACCESS_KEY_ID='YOUR_PROVIDER_ACCESS_KEY'
export AWS_SECRET_ACCESS_KEY='YOUR_PROVIDER_SECRET_KEY'
```

For temporary credentials, export `AWS_SESSION_TOKEN` alongside this pair.
The session token applies only to the default environment credentials.
Erwtensoep skips AWS profile and instance-role discovery and excludes
credentials from repository metadata.

#### Set the service endpoint and region

Supply the service endpoint in the bucket's `server` field or use command-line
flags to select the server and region for one invocation.

```sh
erwtensoep -a s3://my-backups/erwtensoep/work \
  --endpoint-url https://s3.us-east-1.amazonaws.com --region us-east-1 \
  merge "$HOME/backup-source"

erwtensoep -a s3://my-backups/erwtensoep/work \
  --endpoint-url https://s3.us-east-1.amazonaws.com --region us-east-1 cli

erwtensoep -a s3://my-backups/erwtensoep/work \
  --endpoint-url https://s3.us-east-1.amazonaws.com --region us-east-1 fsck -nv
```

`--endpoint_url` and `--endpoint-url` are equivalent. The endpoint must be an
HTTP(S) service URL, without a bucket, prefix, credentials, query, or fragment.
Use HTTPS for hosted services; HTTP is supported for local S3 servers. Endpoint
redirects are not followed, so use the endpoint for the bucket's actual region.
The backend uses Signature Version 4 and path-style bucket addressing.

Examples for specific regions are shown below. Obtain the endpoint and signing
region for **your bucket** from the provider; these are not universal endpoints.

| Provider | Example `--endpoint-url` | Example `--region` | Provider reference |
| --- | --- | --- | --- |
| AWS S3 | `https://s3.us-east-1.amazonaws.com` | `us-east-1` | [AWS service endpoints](https://docs.aws.amazon.com/general/latest/gr/s3.html) |
| IDrive e2 | `https://s3.us-east-1.idrivee2.com` | `us-east-1` | [IDrive S3 API and regional endpoints](https://www.idrive.com/s3-storage-e2/s3-compatible-api) |
| Backblaze B2 | `https://s3.us-west-004.backblazeb2.com` | `us-west-004` | [Backblaze endpoint and key setup](https://www.backblaze.com/docs/en/cloud-storage-get-started-with-a-backblaze-integration) |
| Wasabi | `https://s3.us-east-1.wasabisys.com` | `us-east-1` | [Wasabi regional service URLs](https://docs.wasabi.com/docs/service-urls-for-wasabis-storage-regions) |

For Backblaze, the application key ID is `AWS_ACCESS_KEY_ID` and the application
key is `AWS_SECRET_ACCESS_KEY`; use an S3-compatible application key, not the
master key. [Backblaze S3 authentication](https://www.backblaze.com/apidocs/introduction-to-the-s3-compatible-api)

The region can instead come from `AWS_REGION` or `AWS_DEFAULT_REGION`, in that
order. Explicit `--region` or configured `region` takes precedence. The final
fallback is `us-east-1`; it is not automatic discovery of your provider's region.

To set a default archive and share connection defaults across buckets, add
the following settings to `~/.erwtensoep.json`. The [sample file](../erwtensoep-s3.json)
shows how to use different providers for two buckets.

```json
{
  "archive-dir": "s3://my-backups/erwtensoep/work",
  "storage-backend": "auto",
  "endpoint_url": "https://s3.us-east-1.amazonaws.com",
  "region": "us-east-1"
}
```

Then `erwtensoep merge SOURCE`, `erwtensoep cli`, and other commands use that
archive. Restore's output directory and merge's source directories or tar files remain local
host paths. `--storage-backend s3` is optional and requires an S3 archive URL.
An older configuration with `"storage-backend": "local"` does not prevent an
explicit S3 URL from selecting S3.

The required S3 operations are `GetObject`, `PutObject`, `DeleteObject`,
`HeadObject`, and `ListObjectsV2`. Grant read/list permissions for checking and
browsing, plus write/delete permissions for modification and repair. The tool
does not create buckets, list all buckets, or manage provider policies. A
missing bucket, invalid credentials, and access-denied responses are errors;
they are not treated as corrupt data to delete.

S3 archive commands use the same data format. `compare` and `merge_repo`
accept S3 on either side. Each bucket uses its own configured credentials.
For copies on one service, `merge_repo` first tries
[CopyObject](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CopyObject.html)
with the destination credentials. If the service cannot perform the copy,
erwtensoep reads the source and writes the destination separately.
After a temporary failure, later blocks can still use server-side copy.
If the service denies the operation or does not support it, the rest of
that merge uses direct transfers.

Keys under the chosen prefix retain the local archive's layout. A prefix of
`erwtensoep/work` puts the index at `erwtensoep/work/superblock.json.gz`.
S3 has no real directories, so removing
objects leaves no empty directories to prune. `fsck` can remove invalid keys
and folder-marker objects under `blocks/`, `blobs/`, and `entries/`. Use a
dedicated archive prefix; arbitrary objects in these reserved categories may
be classified as invalid storage objects.

S3 usage differs from local disk usage:

- A full check downloads stored objects. `stats` uses the sizes returned
  by paginated listings of `blocks/` when several blocks are referenced.
  With one block or without listing permission, it uses HEAD requests.
  Neither method downloads the block data.
- `stats` describes current referenced block objects, not a provider billing
  total. Request traffic, metadata, and retained object versions are excluded.
- In a versioned bucket, deletion can create a delete marker while older
  physical versions remain. Reclaiming their space depends on provider version
  and lifecycle settings; erwtensoep does not delete individual S3 version IDs.
  [S3 DeleteObject behavior](https://docs.aws.amazon.com/AmazonS3/latest/API/API_DeleteObject.html)
- Writers need strongly consistent object reads and prefix listings, user
  metadata support and permission to list, read, write and delete objects
  under the repository prefix. This includes `.erwtensoep-writers/`,
  `.erwtensoep.transaction` and `.erwtensoep-transactions/`. Exclude all
  three from automatic lifecycle cleanup.
  See [recovery](#recover) if a stopped process left an S3 claim.

### Use Azure Blob Storage

Create a storage account and a private blob container. The URL
`azure://account/container[/prefix]` selects Azure automatically. Use a
separate prefix for each repository, for example `homejosv`, `etc` and
`var` in one container. Avoid nesting repositories. You can use the
container root for a single repository. Both archive formats work and the
usual repository encryption, verification and restore options apply.

The default authentication method is Microsoft Entra ID through the Azure
SDK's `DefaultAzureCredential`. For example, sign in with `az login` on a
workstation or use a managed identity on Azure. Grant the identity access
to blob data in the container. A writer needs list, read, create, write,
delete and blob lease operations. The **Storage Blob Data Contributor**
role is one option. See [Microsoft's Go setup guide](https://learn.microsoft.com/en-us/azure/storage/blobs/storage-blob-go-get-started).

```sh
erwtensoep -a azure://myaccount/backups/homejosv merge /home/josv
erwtensoep -a azure://myaccount/backups/homejosv verify
erwtensoep -a azure://myaccount/backups/homejosv restore --latest -o /tmp/restored '*'
```

To use an account key instead, set `AZURE_STORAGE_KEY` in the environment
and add the following settings to `~/.erwtensoep.json`.

```json
{
  "repositories": {
    "home-azure": { "url": "azure://myaccount/backups/homejosv" }
  },
  "azure-accounts": {
    "myaccount": {
      "credentials": { "account-key": "$AZURE_STORAGE_KEY" },
      "tier": "Cool"
    }
  }
}
```

Each entry applies to all containers in that account. Command sections
can override `server`, `tier` and the whole `credentials` object separately.
Choose one authentication method per entry.

- Omit `credentials` or set `"credentials": {"entra": true}` for Microsoft Entra ID.
- Set `"credentials": {"account-key": "$AZURE_STORAGE_KEY"}` for a storage account key.
- Set `"credentials": {"sas-token": "$AZURE_STORAGE_SAS_TOKEN"}` for a shared
  access signature. Supply the query string with or without its leading `?`.
  Grant access to all repository blobs for the duration of the operation.
  A read-only connection can use a SAS with read and list permissions.

Keep secrets out of repository URLs. Both secret fields accept explicit
`$NAME` references or literal values protected by [`config encrypt`](#config-encrypt).
The normal service endpoint is `https://account.blob.core.windows.net`.
For a custom endpoint, set `server` to the HTTPS Blob service URL without
a container, query or fragment. HTTP is allowed only on loopback for
[Azurite](https://learn.microsoft.com/en-us/azure/storage/common/storage-use-azurite),
for example `http://127.0.0.1:10000/devstoreaccount1` with an emulator key.

The optional `tier` sets **Hot**, **Cool** or **Cold** on newly uploaded
data blocks. Other objects and uploads without an explicit tier use the
account default. Changing the setting leaves existing blocks in place.
Keep the entire repository online. Exclude it from lifecycle policies
that delete objects or move them to the offline Archive tier. Retention,
soft deletion and versioning may keep older data billable after removal.
Review [Azure access tiers](https://learn.microsoft.com/en-us/azure/storage/blobs/access-tiers-overview)
before choosing a tier for frequently read or short-lived backups.

Use `replicate` to copy a version 1 repository, including snapshots, to
a separate Azure prefix. For example, with the source S3 bucket configured,
preview the transfer and then run it.

```sh
erwtensoep -a azure://myaccount/backups/replica replicate --dry-run s3://my-bucket/work
erwtensoep -a azure://myaccount/backups/replica replicate s3://my-bucket/work
erwtensoep -a azure://myaccount/backups/replica verify
```

`merge_repo`, `replicate` and `compare` accept Azure on either side.
Transfers involving Azure pass through the host running erwtensoep.
See [Azure writer leases](#azure-writer-leases) for interrupted backups.

### Use a tar file as a read-only repository

Pass an existing tar of a repository as the archive location:

```sh
erwtensoep -a tar:///Volumes/S4/tmp/archive.DeepSpaceX.tar cli
erwtensoep -a /path/to/archive.tar ls
erwtensoep -a /path/to/archive.tar stats
erwtensoep -a /path/to/archive.tar restore --latest -o /path/to/output '*'
erwtensoep -a /path/to/archive.tar verify
erwtensoep -a /path/to/archive.tar fsck -nv
```

An existing tar filename still works as shorthand. For a filename without
a tar suffix, use a `tar:///` URL or `--storage-backend tar`.
A directory whose name ends in `.tar` remains a local directory repository.
Tar storage requires an existing regular file; it never creates an archive.

The tar contains the physical repository: its superblock and stored blocks,
blobs, and entries in their usual fan-out layout. Include all of `index/`
for version 1, including any snapshot catalogs. Encrypted archives also
require their original `erwtensoep.key` at the repository root. The containing directory
prefix is detected as with `compare`; use `--tar-prefix=.` for unwrapped
contents or `--tar-prefix=some/directory` for an explicit prefix. Paths outside
the selected prefix, unsafe paths, duplicate file members, damaged headers,
truncated payloads, and non-padding trailing data are errors.

For large backups, an uncompressed tar provides direct access without scratch space.
For gzip tar use `tgz:///path/to/repo.tar.gz`. It needs temporary disk space for
the full uncompressed tar on each invocation. With `zip:///path/to/repo.zip`,
ZIP members open on demand. The `--tar-prefix` option works for all three. Objects inside the tar
retain their usual gzip compression. Hard links resolve to regular members;
symlinks and special files in the storage layout are never followed and are
reported by `fsck`. Sparse tar members are unsupported. Directory records are
ignored, so tar storage has no empty-directory repair work.

Headers are scanned once per command to build an in-memory offset index. The
scan skips payloads by seeking, prints progress on stderr, and does not extract
files or create a sidecar index. Objects are read directly from the tar as
needed. Large tars can take several minutes to index; an interactive `cli`
session reuses its index. Keep the tar unchanged during use. Replacing or
modifying it is detected when objects are opened or the inventory is listed.

The current `superblock.json.gz` is preferred. Read-only repositories also
support legacy `superblock.json` when the compressed index is absent; a corrupt
compressed index does not silently fall back. If only the legacy index exists,
open the repository with `--read-only`. Writable commands refuse to create a
new index over it. If both indexes are missing, `fsck -n` can still inspect
stored objects.

### Protect a repository with read-only mode

Use `--read-only` with local, S3 or Azure repositories. The setting also works as
`"read-only": true` globally, in a command section or on a [named
repository](#named-repositories).

```sh
erwtensoep --read-only -a /path/to/archive cli
erwtensoep --read-only -a /path/to/archive fsck
```

`init`, `merge` (including `--dry-run`), `merge_repo`, `migrate`, `replicate`,
`heal`, `passwd`, `gc`, `prune`, `ln`, top-level `rm`, `rebuild`, mutating `recover`
operations, `snapshot create`, `snapshot delete`, `tombstone add`,
`tombstone remove` and `fsck -y` fail
before opening or indexing the repository, contacting cloud storage, or prompting to create
storage. The interactive shell blocks `ln`, `rm` and tombstone placement before
expanding patterns or prompting. `tombstone list`, command help, navigation
and read commands remain available. In `mc`, the footer shows **READ ONLY**
and the browser blocks Move, Tombstone and Delete.
`fsck` automatically runs as check-only and never asks to apply repairs; it
exits nonzero if discrepancies remain. Reads, statistics, verification and
restore are available. Restore writes to its chosen output directory, and
interactive history retains its normal host-file behavior.

Protection is enforced by the repository API as well as the commands: object
writes, deletions, index writes, rebuilds, merges, removals, and fsck repairs
return a read-only error. Missing repositories are never created in this mode.
`--read-only=false` overrides a configured setting for writable backends.
Tar, gzip tar and ZIP repositories always open read-only. To make changes,
extract a copy to a local directory. If it has only the legacy
`superblock.json`, first gzip that index into `superblock.json.gz` before using
writable commands; legacy-index fallback is limited to read-only access.

### Import files from tar archives

Supply one or more local tar files as merge arguments. Supported filename
suffixes are `.tar`, `.tar.gz`, and `.tgz`, matched without case sensitivity.
No additional flag is required. Tar sources and directories can be mixed:

```sh
erwtensoep -a "$HOME/archives/work" merge backup.tar photos.tar.gz documents.tgz
erwtensoep -a "$HOME/archives/work" merge backup.tar "$HOME/current-files"
erwtensoep -a "$HOME/archives/work" merge --dry-run backup.tar.gz
erwtensoep -a "$HOME/archives/work" merge --single_pass backup.tar.gz
```

For each explicit tar source, including in dry runs, stderr contains:

```text
WARNING: merging files from tar archive "backup.tar"; the tar file itself will not be archived.
```

Erwtensoep reads member contents directly into its archive storage; it does not
extract temporary files or create the member paths on your host. The tar's own
filename is not added to the saved path. Prefixes such as `./` are normalized,
while absolute member names and names containing a `..` component are rejected.
A directory whose name ends in `.tar` still behaves as a directory source.

Regular files retain their tar permissions and modification times. Owner/group
names come from the header; absent names become decimal UID/GID strings.
Symlink targets are stored literally and are never followed during import.
Hard links, including links whose targets appear later, become regular files
sharing the target's content. Their targets must resolve to a regular member
within the same tar; missing targets and cycles are errors. Hard-link identities
are not recreated when restoring. Empty directories, ACLs, and extended
attributes are not represented. Device files, FIFOs, and other unsupported
special members are skipped with a warning.

`--min-size` and `--max-size` apply to each member's logical file size, including
hard links, rather than the tar file's size. Regular `.erwtensoep` members apply
the same inherited basename exclusion rules as source directories, even when
they appear after the files they exclude. These control files are themselves
eligible for import unless excluded or outside the size limits. If a directory
contains several `.erwtensoep` members, the last one's rules apply to the whole
tar source. Symlink and hard-link `.erwtensoep` members are not read as rules.
An included hard link may still import data from a target excluded by name.

By default, erwtensoep reads each tar twice. The first pass validates it and
collects exclusion rules. The second imports its contents. This checks for
gzip checksum errors and truncated input before
the first archive write for that source. Keep source files unchanged during
the operation. An import can still be partial if a storage failure, interruption,
or source change occurs during the second pass. Completed imports from earlier
sources are saved if a later source fails; the command returns an error.

During each pass, `Validating tar` or `Reading tar` on stderr shows the
current member and the amount of uncompressed tar data scanned so far.
The counter starts over for the second pass. These updates appear about
every two seconds and can include files that will be skipped. During import,
stdout lists new files and links, including the target of each new hard link.

Use `merge --single_pass` to read each tar once and decompress each gzip
stream once. The flag applies to explicit tar sources in that command.
Directory sources and `merge_repo` are unchanged. You can combine it with
`--dry-run` to preview the import without writing objects or the index.

In this mode, `Streaming tar` reports scan progress. A `Staging` line means
erwtensoep is processing a candidate file. When it reaches the end, it
checks the gzip trailer, applies the final exclusion rules, resolves hard
links and reports which entries it is adding. The index never includes a
partly processed single-pass tar. Earlier successful sources are still saved
if a later source fails.

**Excluded file data may reach the destination.** Erwtensoep writes new
blocks as it reads, even when a later rule excludes the file. It removes
unneeded new blocks once all paths are known and attempts cleanup on error.
For S3 and Azure this can mean extra uploads and deletes. A versioned bucket may retain
deleted data. Use the default mode when excluded data must stay private.
If cleanup fails or the process is killed, run [`recover`](#recover)
before `fsck -n`.

Only tar files explicitly passed as sources are expanded. A tar found while
walking a directory, or a tar member within another tar, is stored as an ordinary
file. To store a tar container itself, merge its containing directory. Restore,
CLI browsing, version selection, and sharing work normally for imported entries,
whether the erwtensoep archive is stored locally, on S3 or in Azure.

### Preview or limit a merge

```sh
erwtensoep -a "$HOME/archives/work" merge --dry-run "$HOME/backup-source"
erwtensoep -a "$HOME/archives/work" merge --max-size 104857600 "$HOME/backup-source"
```

Size limits are inclusive, in bytes, and apply to regular files. A dry run skips
archive object writes but can still read and compress source data; it is not
necessarily fast. The archive-directory creation prompt still applies.

The running counter shows source bytes processed for the current file in
human-readable decimal units (B, KB, MB, GB, TB), with 1 KB = 1,000 bytes.

To exclude names, put a file called `.erwtensoep` in a source directory:

```text
.git
node_modules
*.tmp
```

Ordinary lines are case-sensitive globs matched against individual child
names. Patterns apply in that directory and its descendants. A matching
directory is skipped entirely. There are no comments, negation rules,
recursive `**` rules or whitespace trimming.

A line starting with `/` is a literal path relative to the directory containing
the rules file. For example, `/build/cache` skips that path and its subtree
while keeping `src/build/cache`. Characters such as `*` and `[` are literal
in these rules. Use `\\` for a backslash, `\n` for a newline and `\r` for a
carriage return. [`tombstone export`](#tombstone-export-directory) writes
this form automatically. Both rule types work in directories and tar imports.

The `.erwtensoep` file itself is archived unless excluded, for example by a
`.erwtensoep` line.

### Browse and read archived files

```sh
erwtensoep -a "$HOME/archives/work" cli
```

An example session:

```text
erwtensoep:/ ls -lah
erwtensoep:/ cd documents
erwtensoep:/documents/ cat -n notes.txt
erwtensoep:/documents/ more -n 20 notes.txt
erwtensoep:/documents/ du -sh .
erwtensoep:/documents/ cd -
erwtensoep:/ exit
```

The prompt is `erwtensoep:<pwd>/`. Paths, including absolute paths and symlink
targets, resolve inside the archive. Reading files does not extract them to the
host filesystem. Use Tab for commands and paths, and Up/Down for command
history. See the [interactive reference](#interactive-command-reference).

To inspect a file's history, run `versions notes.txt`. When you then run
`cat notes.txt`, the command displays a numbered table if multiple versions
exist. For a file with three versions, selecting the second newest looks like:

```text
Choose version (1-3; Enter to skip; q to cancel): 2
```

The selection applies only to that command. `more notes.txt` asks again;
`cat --latest notes.txt` reads the newest without asking. Use `du --latest -sh .`
for a directory total without individual version questions. Files with only
one saved version are processed immediately without a chooser.

### Restore selected files or directories

Restore into a fresh output directory:

```sh
erwtensoep -a "$HOME/archives/work" restore -o "$HOME/restored-work" documents
erwtensoep -a "$HOME/archives/work" restore -o "$HOME/restored-notes" 'documents/*.txt'
```

Output retains archive paths: `documents/notes.txt` becomes
`$HOME/restored-work/documents/notes.txt`. A directory name selects all its
descendants when no same-named file exists; append `/` to select the directory
explicitly. See
[files and directories with the same name](#files-and-directories-with-the-same-name).
To restore the entire example archive, supply each top-level directory and file:

```sh
erwtensoep -a "$HOME/archives/work" restore -o "$HOME/restored-all" documents photos README.txt
```

There is no restore-all switch, and `'*'` does not match paths containing `/`.
Use `ls` or the interactive `ls -A /` to inspect the names first, including hidden
names. Restoring with no patterns is an error.

For each matching file or symlink with multiple versions, choose one numbered
version from the displayed list. Enter skips that path; `q` or EOF without an
answer cancels before any output files are changed. To restore the newest
versions without questions, add `--latest`:

```sh
erwtensoep -a "$HOME/archives/work" restore --latest -o "$HOME/restored-work" documents
```

Restore verifies each regular file's block IDs and lengths, sets permissions
and modification time, and flushes and closes the temporary file before
publishing it. If reading or writing fails, the old destination stays intact.
This guarantee applies per file. Files already restored remain in place.

| Existing path policy | Behavior |
| --- | --- |
| `--overwrite=replace` (default) | Atomically replace an existing regular file or symlink. Refuse to replace a directory or special file. |
| `--overwrite=skip` | Leave existing paths unchanged and continue. |
| `--overwrite=error` | Stop on the first existing path. |

The output directory itself and the parent directories below it must not
be symlinks. Existing links at the final path are replaced as links. Restored
symlinks retain their literal targets, which can point outside the output
directory. Inspect them before following them. Ownership, ACLs, extended
attributes and original directory metadata are not restored.

### Measure sharing and compression

```sh
erwtensoep -a "$HOME/archives/work" stats
```

Read the storage breakdown from top to bottom:

| Stage | What is counted |
| --- | --- |
| Logical file data | Original bytes of every saved regular-file version. |
| After whole-file sharing | Each distinct referenced file content, or blob, once. |
| After block sharing | Each referenced data block once, even if several blobs use it. |
| Stored blocks (gzip) | Actual compressed block object sizes, including gzip overhead. |

For example, 100 MB of logical data becoming 60 MB of unique file contents,
40 MB of unique blocks, and 20 MB on disk represents 40 MB saved by whole-file
sharing, another 20 MB by block sharing, and another 20 MB by compression.
The percentages in the report name their baselines; do not add percentages
with different baselines.

The report also separates general block reuse from sharing between distinct
file paths. Repeated blocks within one file and versions of one path can cause
reuse without cross-file sharing. Gzip can increase the size of small or
incompressible data; that appears as an increase.

`stats` excludes metadata, superblock backups, unreferenced objects, and
filesystem allocation overhead. Use your host's `du` on a local archive directory
for disk usage, or your provider's storage reports for S3 or Azure. The CLI's `du`
instead measures logical sizes of the selected file versions, without
deduplication; `du --latest` uses the newest versions without asking.

### Remove archived paths

The top-level command lists matching paths and asks once before removal:

```sh
erwtensoep -a "$HOME/archives/work" rm documents/obsolete.txt
erwtensoep -a "$HOME/archives/work" rm 'documents/*.tmp'
```

A bare name selects only the exact file or symlink when it exists, otherwise
it selects directory descendants. Append `/` to select descendants explicitly
and preserve any same-named file. Top-level `rm` does not require `-r`. See
[removing a collision](#removing-a-collision-with-top-level-rm) for examples.
The interactive shell has Unix-style options instead:

```text
erwtensoep:/ rm -i documents/obsolete.txt
erwtensoep:/ rm -riv old-project
```

For a path with multiple versions, both commands show a numbered version list
and ask which ones to remove. Enter numbers/ranges such as `1,3-5`, or `all`.
Enter alone skips that path; `q` cancels the command. Use `--all-versions` to
select every version without the chooser. The top-level command asks for final
confirmation; the interactive command removes single-version paths immediately
unless `-i` is specified. Its directory removal requires `-r` or `-R`.
Shared blobs and blocks remain as long as a surviving file version needs
them. Unused objects and their empty physical parent directories are removed
recursively. Source files are unaffected.

### Check and repair an archive

Start with a check that never applies changes:

```sh
erwtensoep -a "$HOME/archives/work" fsck -nv
```

For a report followed by a repair prompt:

```sh
erwtensoep -a "$HOME/archives/work" fsck -v
```

Keep the archive idle throughout the scan, review, and repair. Read the proposed
actions before accepting: repair discards unusable objects and entries. After
repair, run `fsck -nv` again to confirm consistency. Recoverable files with no
surviving pathname appear under `lost+found/<blob-hash>` and can be browsed or
restored normally.

Choose the maintenance command according to the task:

| Command | Purpose | Writes |
| --- | --- | --- |
| `verify --shallow` | Compare stored object names with a loadable index; skip decompression. | None. |
| `verify` | Also decompress stored objects to detect gzip corruption. | None. |
| `fsck -n` | Validate layout, hashes, metadata, and references, even with a damaged or missing index; list proposed repairs. | None. |
| `fsck` | Perform the full check and offer repairs. | Only after confirmation. |
| `fsck -y` | Perform the full check and apply the reported repairs. | Automatic repair. |
| `rebuild` | Construct a separate index from existing descriptors. | `rebuilt_superblock.json`; does not replace the active index. |

## Configuration

The JSON keys `encrypt`, `verify-transfers` and `index-cache-bytes` set the
corresponding options. For example, `{"merge":{"encrypt":true}}` requires
an encrypted destination for `merge`. Use `config COMMAND` to inspect the
effective settings before running it. Password files stay on the command line.

Configuration is read from `~/.erwtensoep.json`. The similarly named file in
the repository is an example. After editing your home configuration, run
[`erwtensoep config`](#config-command) to check it and see which settings apply.

```json
{
  "archive-dir": "file:///absolute/path/to/archive",
  "storage-backend": "auto",
  "merge": {
    "min-size": 0,
    "max-size": 104857600,
    "sb-write-threshold": 1000000000,
    "workers": 4
  },
  "restore": {
    "output-dir": "/absolute/path/to/restored-files"
  },
  "verify": {
    "shallow": false
  }
}
```

Explicit command-line flags override configuration. A command's section
overrides top-level configuration; top-level values override built-in defaults.
Flag settings apply where the command has a corresponding flag. Recognized
command sections include `init`, `merge`, `merge_repo`, `migrate`, `ls`, `file`, `cli`,
`mc`, `mcp`, `ln`, `rm`, `restore`, `verify`, `compare`, `fsck`, `stats`, `rebuild`, `recover`,
`snapshot`, `tombstone`, `passwd`, `prune`, `gc`, `replicate`, `heal`, `diff`, `history`,
`export`, `mount`, `hello` and `recipe`.

Use the top-level [`repositories` map](#named-repositories) to define names.
The other settings are `archive-dir`, `storage-backend`, `read-only`, `tar-prefix`,
`endpoint_url`, `region`, `azure-accounts`, `s3-buckets`, legacy `s3-credentials`, `min-size`, `max-size`,
`dry-run`, `auto-recover`, `change-detection`, `copy_blocks`, `sb-write-threshold`, `output-dir`,
`overwrite`, `workers`, `shallow`, `index-cache-bytes`, `encrypt` and `verify-transfers`. Set `change-detection` in the `merge` section and
`overwrite` in the `restore` section. JSON sizes are
integer byte counts. Repository addresses use the same name, URL and bare-path rules
as `-a`. Paths in JSON are literal. Only `access-key` and `secret-key` in the
[S3 bucket settings](#configure-s3-by-bucket) support
leading `$` environment references. The `ln` section accepts shared repository
settings. Choose the version for each invocation with `--version`. The
`merge --single_pass` flag and fsck's `yes`, `no`, and `verbose` flags are
command-line only. History has its own file.

### Parallel block processing

Use `--workers N` with `merge`, `merge_repo`, `migrate` or `verify`. The default is 1
and the allowed range is 1 through 64. Set `"workers": 4` at the top level
of `~/.erwtensoep.json` to set a shared default. A command section such as
`"verify": {"workers": 8}` overrides that value. The flag overrides both.

```sh
erwtensoep -a @main merge --workers 4 ./photos
erwtensoep -a @main merge_repo --workers 4 @offsite
erwtensoep -a @main verify --workers 8
```

More workers can help when compression or cloud request latency limits
throughput. Each worker can hold a 1 MiB block, compressed data and
compression buffers. Reduce the count if memory use or provider throttling
increases. The count applies to one command. A merge still takes a single
writer lock and preserves the repository format.

## Subcommand reference

Choose a command below for its arguments, examples and options. See also
[global options](#global-options) and the [interactive shell](#interactive-command-reference).

Uppercase words stand for values you supply. Brackets mark optional arguments
and `...` means you can repeat the argument. Quote archive patterns in your
host shell. For `merge_repo`, `replicate`, `migrate` and `heal`, `-a` selects
the destination and `SOURCE` is the repository to read.

| Task | Commands |
| --- | --- |
| Back up and restore | [`init`](#init) · [`merge SOURCE...`](#merge-source) · [`ls [PATTERN...]`](#ls-pattern) · [`history PATH`](#history-path) · [`ln SOURCE DESTINATION`](#ln-source-destination) · [`restore -o DIRECTORY PATTERN...`](#restore--o-directory-pattern) · [`export -o FILE [PATTERN...]`](#export--o-file-pattern) · [`rm PATTERN...`](#rm-pattern) |
| Browse and compare | [`file PATH`](#file-path) · [`cli`](#cli) · [`mc`](#mc) · [`mcp`](#mcp) · [`mount DIRECTORY`](#mount-directory) · [`stats`](#stats) · [`diff [RIGHT]`](#diff-right) · [`compare [LEFT] RIGHT`](#compare-left-right) |
| Manage snapshots and storage | [`snapshot`](#snapshot-commands) · [`snapshot create NAME`](#snapshot-create-name) · [`snapshot list`](#snapshot-list) · [`snapshot delete NAME`](#snapshot-delete-name) · [`prune`](#prune) · [`gc`](#gc) · [`passwd`](#passwd) |
| [Block paths](#tombstone-commands) | [`tombstone add PATH...`](#tombstone-add-path) · [`tombstone list`](#tombstone-list) · [`tombstone export [DIRECTORY]`](#tombstone-export-directory) · [`tombstone remove PATH...`](#tombstone-remove-path) |
| Copy, check and repair | [`merge_repo SOURCE`](#merge_repo-source) · [`replicate SOURCE`](#replicate-source) · [`migrate SOURCE`](#migrate-source) · [`verify`](#verify) · [`fsck`](#fsck) · [`heal SOURCE`](#heal-source) · [`recover`](#recover) · [`rebuild`](#rebuild) |
| Configure and get help | [`config [COMMAND]`](#config-command) · [`config encrypt`](#config-encrypt) · [`help [COMMAND]`](#help-command) · [`completion SHELL`](#completion-shell) · [`hello`](#hello) · [`recipe`](#recipe) |

### `config [COMMAND]`

Validate `~/.erwtensoep.json` and print the effective settings as formatted
JSON. No archive is required. The command never creates a directory, opens a
repository, indexes a tar or contacts cloud storage. If the optional file is absent,
erwtensoep reports that on standard error and uses the built-in defaults.

```sh
erwtensoep config
erwtensoep config --check
erwtensoep config merge
erwtensoep -a @offsite --read-only config restore
```

| Invocation | Result |
| --- | --- |
| `config` | Shared settings and named repositories, with command-specific settings and differences under each command name. |
| `config COMMAND` | The settings that apply to one command, including inherited defaults and explicit global flags. The named command does not run. |
| `config --check` | A short success message without a settings report. Invalid configurations return a nonzero exit status in every mode. |

For a selected repository, `archive-dir` shows the selection, such as
`@offsite`. The `resolved-archive` and `resolved-backend` fields show where
it points and which backend will be used. The report accounts for read-only
aliases and tar storage. For S3, it resolves the server and signing region
and shows the older `s3-credentials` entries under `s3-buckets`.

`access-key`, `secret-key`, `account-key` and `sas-token` appear as `[redacted]`, including when
they use environment references. The default AWS credential source appears
as `AWS environment`. The report contains repository paths, bucket names and
server addresses. Review these before sharing it. Keep the original file,
since the report includes derived fields and cannot restore the hidden keys.

Validation checks the entire file even when you name a single command.
It catches malformed JSON, unknown or duplicate keys, nulls, misplaced
settings, invalid repository references, incompatible backends, unsafe tar
prefixes, invalid size ranges, incomplete S3 key pairs and conflicting Azure credentials. Each explicit
`$NAME` reference must be set and nonempty, including in unused buckets and accounts.
Ordinary archive commands also reject unknown and duplicate fields and nulls.
They look up credentials only for the selected
buckets and storage accounts. A selected S3 repository needs a server. The check does not test
default AWS or Microsoft Entra credentials, permissions, connectivity or repository contents.
For encrypted keys, inspection checks the format without asking for a
password. Erwtensoep authenticates each protected value when it uses it.

### `config encrypt`

Run this command after adding literal S3 keys, Azure account keys or SAS tokens to `~/.erwtensoep.json`.

```sh
erwtensoep config encrypt
```

Choose a strong, unique configuration password and save it in a password
manager. If you lose it, you will need to replace the encrypted values with
credentials from another source.

Both `config encrypt` and commands that use encrypted credentials select
the password in this order.

1. `--config-password-file FILE` accepts files up to 64 KiB and removes one
   final line ending (LF, CRLF or CR). Spaces are preserved.
2. `ERWTENSOEP_CONFIG_PASSWORD` supplies the literal password, including
   any spaces or line endings. A job scheduler can set it for a backup.
3. If neither is specified, erwtensoep prompts in a terminal. Input stays
   hidden. Confirm a new password by typing it twice. Piping a password
   into standard input fails.

An empty, unreadable or incorrect password source stops the operation.
Erwtensoep never tries a lower-priority source after a failure. File and
environment inputs require no interactive confirmation.

For unattended backups, keep the password file outside the repository and
the directories you back up. Restrict access to the backup account.

```sh
chmod 600 /secure/config.pass
erwtensoep --config-password-file /secure/config.pass config encrypt
erwtensoep --config-password-file /secure/config.pass -a @work merge /data
```

For several commands in one Bash session, read the password once and
export it inside a subshell. Each command inherits it until the subshell
exits.

```bash
(
  IFS= read -rs -p "Configuration password: " ERWTENSOEP_CONFIG_PASSWORD || exit 1
  printf '\n'
  export ERWTENSOEP_CONFIG_PASSWORD
  erwtensoep -a @work merge /data &&
    erwtensoep -a @work stats
)
```

For an encrypted repository, supply its separate `--password-file FILE`
alongside either configuration password source.

The command encrypts every literal `access-key` and `secret-key` under
`s3-buckets` and the older `s3-credentials` map. It also encrypts `account-key`
and `sas-token` under `azure-accounts`. This includes command overrides.
It preserves `$NAME` references without reading their values. Other settings,
including bucket and account names, servers and paths, stay readable. The command
replaces the file atomically with owner-only permissions (`0600`). It makes
no plaintext backup. Earlier copies and backups may still contain your keys.

Keep each `ENC[v1:…]` value in its original bucket or account, section and field.
After adding or replacing a literal key, rerun `config encrypt`. If encrypted
keys remain, supply the existing password to protect the new keys.
If there are no new literal keys, the command exits without reading a
password or rewriting the file.

Archive commands read the password only when they first need an encrypted
credential for S3 or Azure. One unlock covers the whole invocation, including
both sides of `compare` or `merge_repo`. Local archives, unused buckets and accounts,
settings overridden by a command and redacted `config` reports never need
the configuration password. Using `$NAME` references for both keys or the
[default AWS environment credentials](#use-default-credentials) also skips
the configuration password.

### Repository maintenance and recovery

Use [`recover`](#recover) for unfinished writes or a damaged index. Use
[`heal`](#heal-source) when the index identifies damaged or missing objects
and you have a second copy. Before deleting data, stop other readers and
writers, including mounts, and keep an independent backup.

#### `init`

Create an empty repository and write its first index. A missing local directory
is created without a prompt. An existing destination must be empty. For S3,
create the bucket first. For Azure, create the container first. Use an
empty prefix in either case.

```sh
erwtensoep -a /backup/work init --encrypt
erwtensoep -a /backup/work merge /work
erwtensoep -a /backup/work verify
```

| Option | Effect |
| --- | --- |
| `--archive-version 1` | Default for `init`. Uses SHA-256 IDs and a segmented index. Supports snapshots. |
| `--archive-version 0` | Create a legacy archive for compatibility. |
| `--encrypt` | Set a repository password before adding data. Keep a backup of `erwtensoep.key`. |

A first plaintext `merge` without `init` defaults to version 0. An existing
repository keeps its format. Use [`migrate`](#migrate-source) to convert one.

#### `passwd`

Change the passwords for an encrypted repository. The command prompts for
a current password and a new one. By default it **replaces all passwords**
in the live key header. Use `--add` to retain the existing passwords and
add an independent recovery password. The limit is eight.

```sh
erwtensoep -a @work passwd --add
erwtensoep -a @work --password-file /secure/old.pass passwd --new-password-file /secure/new.pass
```

The first example adds a password. The second replaces all passwords using
files. Each change rewrites only `erwtensoep.key`. Back up the updated header.
The first change to a legacy header upgrades it, after which older binaries
cannot open it. **An old password and a copy of the old header can still
unlock the data.** To change the underlying data key, use
[`replicate --encrypt`](#replicate-source) with a fresh destination.
For S3 or Azure credentials in the configuration file, use [`config encrypt`](#config-encrypt).

#### `prune`

Remove older live versions or named snapshots according to a retention policy.
Specify at least one count. You can combine the two counts and an age limit.

```sh
erwtensoep -a @work prune --keep-last 3 --older-than 720h --dry-run
erwtensoep -a @work prune --keep-snapshots 12 --dry-run
```

| Option | Effect |
| --- | --- |
| `--keep-last N` | Keep at least the newest N live versions of each path. Minimum 1. |
| `--keep-snapshots N` | Keep the newest N snapshots by creation time. **Zero selects all snapshots for removal**, subject to the age limit. |
| `--older-than DURATION` | Only remove eligible versions with older modification times or snapshots with older creation times. `720h` means 30 days. |
| `--dry-run` | Show how many versions, snapshots, objects and bytes would be removed. |
| `-y`, `--yes` | Apply the policy without a confirmation prompt. |

Omitting either count leaves that category unchanged. Retained snapshots
protect all their versions, so removing live versions may release no bytes.
The preview excludes new index writes. Review the preview, then repeat
without `--dry-run` to confirm interactively.

#### `gc`

Collect unreachable repository objects and obsolete index segments.
Collection protects the live index, all snapshots and references in available
backup indexes. An unreadable backup stops collection. Use [`prune`](#prune)
to change which versions and snapshots you retain.

```sh
erwtensoep -a @work gc --dry-run
erwtensoep -a @work gc
```

The first command previews the object count and stored bytes. The second
asks for confirmation. Use `-y` or `--yes` to delete without prompting.
Both `gc` and `prune` require a writable repository even for previews.

#### `replicate SOURCE`

Copy missing live versions and named snapshots from `SOURCE` into the
destination selected by `-a`. Destination-only history stays in place.
A conflicting snapshot name stops the operation. An empty destination
inherits the source format. Existing repositories must use the same format.

```sh
erwtensoep -a @backup replicate --encrypt --dry-run @work
erwtensoep -a @backup replicate --encrypt @work
erwtensoep -a @backup verify
```

Keep the source idle. `--dry-run` previews transfers. `--encrypt` requires
an encrypted destination. **A new destination otherwise defaults to plaintext**
even when the source is encrypted. Use `--source-password-file FILE` for
a separate source password. It defaults to `--password-file`.

Replication makes independent copies of missing blocks. It preserves paths
deleted from the source and skips objects already indexed at the destination.
Use [`heal`](#heal-source) to repair those objects or
[`merge_repo`](#merge_repo-source) to import only live versions.

#### `heal SOURCE`

Repair an existing destination selected by `-a` using a separate repository
of the same format as a read-only donor. Keep both repositories idle.
Use `--source-password-file FILE` if the donor uses a different password.

```sh
erwtensoep -a @work heal --dry-run @backup
erwtensoep -a @work heal @backup
erwtensoep -a @work verify
```

`--dry-run` checks the proposed replacements. Running without it writes
repairs without a confirmation prompt. The command validates donor blocks,
descriptors and index segments against the destination index before
replacing anything. It leaves the live index and passwords in place.
If interrupted, rerun it. For a damaged root index, see [`recover`](#recover).

### History, logical comparison and export

#### `history PATH`

List every saved version of one exact archive-relative path, including
versions retained only by snapshots. Each row shows the entry ID, modification
time, mode, size, status and snapshot names.

```sh
erwtensoep -a @work history projects/notes.txt
```

- `current` is the live version that `restore --latest` selects.
- `saved` is another version still in the live index.
- `snapshot only` means a named snapshot is needed to restore the version.

For a single view, use [`versions FILE`](#versions-file) inside `cli`.
Reimporting an earlier payload with the same timestamp can make that version
current again without creating a duplicate.

#### `ln SOURCE DESTINATION`

Give one regular-file version a second path in the same writable archive.
Both index formats support this. With no selector, `ln` uses the same
version as `restore --latest` and never asks you to choose.

```sh
erwtensoep -a @work history projects/notes.txt
erwtensoep -a @work ln projects/notes.txt saved/current.txt
erwtensoep -a @work ln --version 2 projects/notes.txt saved/previous.txt
```

| Selector | Version linked |
| --- | --- |
| Omitted or `--version latest` | The current live version. |
| `-v N` or `--version N` | Position among live versions, newest first. `1` selects the latest and `2` selects the previous version. |
| `-v ID` or `--version ID` | The full entry ID in the first column of [`history SOURCE`](#history-path) for a row marked `current` or `saved`. |

Numbers can change when you add or remove versions. Use the full ID in
scripts. Rows marked `snapshot only` are excluded from numbering and cannot
be linked.

Supply two literal paths relative to the archive root. Include the new file
name even when the parent directory already exists. Missing directories are
inferred. The selected source version must be a regular file. The command
rejects existing destinations, including inferred directories, paths under a
file or symlink, and paths blocked by [tombstones](#tombstone-commands).

The new path starts with one version and keeps the selected file's metadata,
blob and blocks. The paths have independent histories. You can remove the
original and still restore the linked version. Restoring both paths creates
two separate files.

##### Batch links

Use `ln --batch FILE` in place of the two path arguments to create every
link in one transaction. Save a nonempty JSON array in a local file such
as `links.json`.

```json
[
  {"source": "inbox/a.jpg", "destination": "Photos/a.jpg"},
  {"source": "inbox/a.jpg", "destination": "Albums/Trip/a.jpg"},
  {"source": "notes.txt", "destination": "Work/previous.txt", "version": "2"},
  ["music/track.mp3", "Favorites/track.mp3"]
]
```

```sh
erwtensoep -a @work ln --batch links.json
```

Each item can be an object or a two-string `[source, destination]` pair.
Use an object's optional `version` string to select a full live ID, a
newest-first number, or `"latest"`. Omitted selectors use the command's
`--version` value, which defaults to the latest version.

All paths are literal and relative to the archive root. A source can appear
more than once. Every source must exist before the batch starts. A newly
linked path cannot serve as a source in that batch. Each destination must be
new and unique, and no destination may be a parent of another. Invalid JSON,
a missing version, a symlink or a path conflict rejects the entire batch.
A successful batch advances the archive by one generation in either format.

#### `diff [RIGHT]`

Compare the latest visible version of each path. Output identifies added
and removed paths, type changes, changes to file contents or symlink targets,
and metadata differences. Changes are reported from left to right.

```sh
erwtensoep -a @work --snapshot friday diff
erwtensoep -a @work --snapshot friday diff --right-snapshot monday
erwtensoep -a @work diff --right-snapshot friday @backup
```

`-a` selects the left repository. `--snapshot` selects its saved view.
`RIGHT` defaults to the same repository, and `--right-snapshot` selects
the right view. An unspecified view is live. With no `RIGHT` argument,
supply at least one snapshot name. For a separate repository, use
`--source-password-file FILE` to override `--password-file` for the right side.

Status 0 means equal trees and 3 means differences. Matching formats use
content IDs. Cross-format comparisons read file data. Use [`verify`](#verify)
to check stored data and [`compare`](#compare-left-right) to check physical copies.

#### `export -o FILE [PATTERN...]`

Write the latest selected files and symlinks to an ordinary **unencrypted
tar**, even when the repository is encrypted. With no patterns, export the
whole view. Patterns follow [restore selection rules](#restore--o-directory-pattern).
An explicit selection with no matches fails. Export a file and its same-named
directory separately.

```sh
erwtensoep -a @work --snapshot friday export -o /tmp/friday.tar.gz projects/
erwtensoep -a @work export --output - | tar -tf -
```

`-o FILE` or `--output FILE` is required. Use a new file outside the
repository. A `.tar.gz` or `.tgz` suffix enables compression, as does `--gzip`.
Use `-o -` for stdout. A failed export can leave a partial stream on stdout.
The tar contains ordinary files, so use [`merge`](#merge-source) to import it.
To copy repository history, use [`replicate`](#replicate-source).

### `mount DIRECTORY`

Install FUSE on Linux or macFUSE on macOS and create an empty directory
outside the repository. Keep the foreground command running while browsing.

```sh
mkdir -p /tmp/work-view
erwtensoep -a @work --snapshot friday mount /tmp/work-view
```

The read-only mount shows one generation and fetches file blocks on demand.
It refuses execution, ambiguous file/directory trees and symlink targets
that are absolute or contain `..` components. Close open files, then unmount
through the operating system or press Ctrl+C. Stop the mount before changing
the repository. The [`--index-cache-bytes` limit](#global-options)
covers compressed segments. The full metadata tree takes additional memory.

### Snapshot commands

A version 1 snapshot captures **every saved version** of all live paths.
Ordinary live deletions leave snapshots intact. Adding a
[`tombstone`](#tombstone-commands) also deletes matching versions in snapshots.
Both plaintext and encrypted repositories support snapshots. Use
[`migrate`](#migrate-source) to convert a version 0 repository.

#### `snapshot create NAME`

Save the current generation without copying file data. Choose a unique,
case-sensitive name up to 255 UTF-8 bytes. Empty names, `.`, `..`, slashes,
backslashes, control characters and leading or trailing whitespace are invalid.

```sh
erwtensoep -a @backup snapshot create friday
```

#### `snapshot list`

List names, captured generations and creation times. The alias is `snapshot ls`.
Listing works on read-only and packed repositories. Creating or deleting a
snapshot requires write access and advances the live generation.

```sh
erwtensoep -a @backup snapshot list
erwtensoep -a @backup --snapshot friday ls
erwtensoep -a @backup --snapshot friday mc
erwtensoep -a @backup --snapshot friday verify
erwtensoep -a @backup --snapshot friday restore --latest -o /tmp/recovered '*'
```

`--snapshot NAME` selects a read-only view for `ls`, `file`, `restore`, `stats`,
`verify`, `cli`, `mc`, `diff`, `export` and `mount`. The shell and file
manager block edits. `--latest` selects the newest version **within that view**.

#### `snapshot delete NAME`

Delete a snapshot after confirmation. The alias is `snapshot rm`.
Use `-y` or `--yes` to skip the prompt.

```sh
erwtensoep -a @backup snapshot delete friday
```

Deletion is irreversible. It releases entries, blobs and blocks only when
no other snapshot or live path needs them. Superseded index segments can
still occupy space. See [`gc`](#gc) for cleanup. Snapshots share storage
with the live archive, so keep an independent backup against damage or loss.

### Tombstone commands

A tombstone permanently removes a path and prevents later imports from
putting it back. It works in version 0 and version 1 repositories.
**Adding a tombstone also changes existing snapshots.** To delete only
live versions and keep the snapshots intact, use [`rm`](#rm-pattern).
To exclude future source files without deleting anything, use
[`.erwtensoep` rules](#preview-or-limit-a-merge).

To place a marker while browsing, use [`tombstone add` in the shell](#tombstones-in-the-shell)
or [F7 in the file manager](#mc). All three interfaces enforce the same
path and snapshot rules.

#### `tombstone add PATH...`

Supply literal paths relative to the archive root. Quote shell metacharacters.
A marker for `projects/cache` covers that exact file or symlink **and**
every path below `projects/cache/`, even if the archive holds both a file
and a directory with that name. It leaves `projects/cache2` and
`other/projects/cache` alone. A trailing slash is optional. The command
rejects absolute paths, the root, empty components, `.` and `..` components.
You can block a path before it appears in the archive.

```sh
erwtensoep -a @work tombstone add --dry-run projects/cache old.log
erwtensoep -a @work tombstone add projects/cache old.log
erwtensoep -a @work tombstone list
erwtensoep -a @work verify
```

Review the preview first. It counts new markers, distinct versions across
all views and affected snapshots. Adding the same marker twice has no
additional effect. Without `--dry-run`, the command asks for confirmation.
Use `-y` or `--yes` to skip the prompt. Each affected snapshot keeps its name
and creation time, even if empty. Removing a marker cannot restore the
deleted versions. Keep an independent backup if you may need them again.

The deletion releases stored data only when no remaining path or snapshot
references it. It leaves source files, independent copies and shared blocks
intact. Old index backups and superseded segments can retain metadata.
Restoring an earlier index can change the set of markers. Use a version of
erwtensoep with tombstone support for **all writers** to this repository.
Older writers can drop the markers when saving the index.

The destination's markers apply to directory and tar imports, both tar
processing modes, `merge_repo` and `replicate`, including incoming snapshots.
Moving a file onto a blocked path in `mc` fails. `merge_repo` imports live
versions only. `migrate` and `replicate` to a new, uninitialized repository
carry the source markers forward. Replication into an existing repository
keeps its own markers and never applies source deletions to destination files.

#### `tombstone list`

Print one marker per line in sorted order. Paths containing control characters
are quoted and escaped. The alias is `tombstone ls`. Ordinary
`ls` and restore operations only see surviving entries. You can list and
export markers from read-only and packed repositories. Adding or removing
markers requires write access, including for previews.

#### `tombstone export [DIRECTORY]`

Add all missing markers to `DIRECTORY/.erwtensoep`. Choose the directory
you pass to `merge` as the source. Omitting it uses the current directory.
Use `--dry-run` to count additions without writing. The command preserves
existing rules, creates the file if needed and skips duplicate marker lines.
It refuses a symlink in place of the rules file.

```sh
erwtensoep -a @work tombstone export --dry-run "$HOME/backup-source"
erwtensoep -a @work tombstone export "$HOME/backup-source"
```

For the earlier example, the following lines let other repositories skip
these paths when they import this source. The leading slash anchors each
literal rule to the directory containing `.erwtensoep`.

```text
/old.log
/projects/cache
```

Export writes the path names in plaintext, even for an encrypted repository.
It does not change any other repository's saved versions. The rules file
is itself eligible for backup unless you exclude it.

#### `tombstone remove PATH...`

Remove only the exact named markers. Aliases are `tombstone rm` and
`tombstone delete`. Use `--dry-run` to preview. A parent marker still blocks
its descendants, and removing a parent leaves any explicit child markers
in place.

```sh
erwtensoep -a @work tombstone remove projects/cache
```

To resume importing this path, also remove any matching rules from the
source's `.erwtensoep` files, then run `merge` again. Exported rules remain
independent of the archive.

### `merge SOURCE...`

A first plaintext `merge` without `init` defaults to version 0. `merge --encrypt` defaults
to version 1 unless you explicitly select version 0. For SHA-256 object names and a
segmented index, start with an empty destination and run
`erwtensoep -a /backup/new merge --archive-version 1 /photos`.
Existing archives keep their version automatically. Giving an explicit
version of `0` or `1` checks that it matches. For a format change, use
[`migrate`](#migrate-source).

Add files and symlinks from one or more source directories or the contents of
explicit `.tar`, `.tar.gz`, and `.tgz` files. Print a `WARNING` for every tar
source to explain that its contents will be imported. New versions are
retained alongside earlier ones. Source paths are
local host paths. At least one source is required; ordinary standalone files
are not accepted as sources. See [tar imports](#import-files-from-tar-archives).

Archive paths and symlink targets must be valid UTF-8 so they survive a JSON
round trip unchanged. A directory merge reports an invalid name or target as
a file error. A tar import rejects that source if it encounters such a name
or target, or an invalid UTF-8 owner or group name.

| Option | Default | Meaning |
| --- | --- | --- |
| `--archive-version 0\|1` | automatic | Choose the format when creating an archive or check an existing format. |
| `--encrypt` | `false` | Require an [encrypted destination](#encrypt-a-repository). |
| `--change-detection MODE` | `content` | Use `content`, `precise` or `fast`. See [change detection](#change-detection). |
| `--min-size BYTES` | `0` | Smallest regular file to include. |
| `--max-size BYTES` | `9223372036854775807` | Largest regular file to include. |
| `--dry-run` | `false` | Preview changes without creating a directory, taking the writer lock or writing archive data. |
| `--auto-recover` | `true` | [Resolve an unfinished transaction](#automatic-recovery-during-merges) before merging. Dry runs skip recovery. |
| `--no-auto-recover` | `false` | Leave S3 writer claims and pending destination journals for manual recovery. |
| `--workers N` | `1` | Compress and store up to N blocks of the current file concurrently, including tar members. |
| `--single_pass` | `false` | Read each tar once. Excluded blocks may be stored temporarily. |
| `--sb-write-threshold BYTES` | `1000000000` | Flush the index after this many uncompressed object bytes. Checkpoints are deferred during a single-pass tar import. |

Each source saves its completed changes before the next source starts.
Cancellation preserves previously committed checkpoints and sources.
An S3 or Azure upload batch can contain objects from several files. If the batch
fails, the merge stops and rolls back changes since the last checkpoint.
The threshold counts uncompressed object bytes. See [merge tasks](#create-an-archive-and-add-files)
and [exclusion rules](#preview-or-limit-a-merge).

### `migrate SOURCE`

Convert a version 0 repository into an independent version 1 copy. Select a
**separate, empty destination** with `-a` and pass the original as `SOURCE`.
Use a directory, S3 or Azure URL, or named repository on either side. The source can
also be a packed repository. A read-only source is fine.
The destination must allow writes, including when previewing.
To create an [encrypted copy](#encrypt-a-repository), add `--encrypt`.
Use `--password-file FILE` for the destination. For an encrypted source
with a different password, also supply `--source-password-file FILE`.

```sh
erwtensoep -a @new migrate --dry-run @old
erwtensoep -a @new migrate --workers 4 @old
erwtensoep -a @new verify
erwtensoep -a @new fsck -n
```

Keep the source idle. Even a preview reads all indexed descriptors and
decompresses each distinct block once. With S3 or Azure this can incur download
charges. `--dry-run` writes nothing and reports counts and uncompressed
block bytes. `--workers N` controls parallel block reads and writes. Both
settings can be set under `"migrate"` in `~/.erwtensoep.json`.

Migration preserves all indexed file versions, paths, symlinks, metadata,
block order and sharing. It assigns new IDs, starts a new generation history
and leaves the source unchanged. When two versions have exactly the same
modification time and revision, their IDs break the tie. The new IDs can
change which of those versions `--latest` selects. Old backups, unindexed
files and transaction journals stay behind. Use `fsck -n` on the source first if you suspect damage.
Allow space for a full copy. The command publishes the destination once, at
the end. If interrupted, run `recover` on the destination before retrying.

Version 1 requires an updated reader. Keep `index/` alongside
`superblock.json.gz`, including in tar copies. Each save reuses unchanged
segments. Older segments are retained for previous manifests and can
consume additional space over time. `compare` checks physical paths and
bytes, so a migrated copy will differ from the original. Use `verify`,
`fsck -n` and a trial restore before retiring your original.

### `merge_repo SOURCE`

Add missing saved versions from the source's live index. Source snapshots
stay in the source. Destination snapshots remain unchanged. To copy snapshots
as well, use [`replicate`](#replicate-source).

Select the destination with `-a` or `archive-dir`. The single argument is
always the source. Both accept [named repositories](#named-repositories).
An empty destination adopts the source format. Two existing repositories
must have the same format. To combine versions 0 and 1, [migrate](#migrate-source)
the version 0 repository into an empty location first.

Use `--encrypt` to require an [encrypted destination](#encrypt-a-repository).
A new destination otherwise defaults to plaintext, even for an encrypted
source. `--password-file FILE` applies to both repositories unless you
override the source password with `--source-password-file FILE`.

```sh
erwtensoep -a /backup/main merge_repo --dry-run /backup/older
erwtensoep -a /backup/main merge_repo /backup/older
erwtensoep -a @main merge_repo @offsite
erwtensoep -a s3://my-backups/work merge_repo /backup/main
erwtensoep -a /backup/main merge_repo /snapshots/repository.tar
erwtensoep -a /backup/independent merge_repo --copy_blocks /backup/main
```

The source opens read-only and must have a readable index. You can use
a tar, gzip tar or ZIP copy of a repository. Use `--tar-prefix PREFIX` to
specify its enclosing directory. To import a tar of ordinary files, use
[`merge`](#merge-source). The destination must be writable. Keep both
repositories idle during the merge.

By default, `merge_repo` [resolves a pending journal](#automatic-recovery-during-merges)
in the destination, even when all source versions are already present.
Use `--no-auto-recover` to stop if a journal is pending. The source
always stays read-only.

For a tar repository, erwtensoep first indexes the tar members. It then
checks both repositories and lists each missing version on stderr as it
starts processing it. Each line shows the archived path, version ID and
file size or symlink target. A path appears once per new version, newest
first, even when all its data is already in the destination. Versions already
present are skipped. Block transfer updates also go to stderr, and the final
totals go to stdout.

Use `--workers N` to transfer or estimate up to N blocks concurrently,
including blocks from different files. The default is 1. With more workers,
several version announcements can appear before their transfer totals.

Use `--dry-run` to preview the merge without creating directories, linking
or copying blocks, or writing either repository. Each planned version is
marked `Dry run: would merge`. A missing local destination
is treated as empty. The preview counts each saved file or symlink version
as one entry. Shared blobs and missing blocks each count once.

The preview shows the uncompressed size and the stored, compressed size of
the missing blocks. The estimated client transfer counts the compressed
bytes that erwtensoep expects to copy directly. It excludes metadata,
protocol overhead, hard links and S3 server-side copies. If a filesystem
or S3 service refuses a link or server-side copy, the real merge may need
to transfer more data. Combine `--dry-run` with `--copy_blocks` to see the
cost of independent local copies.

To preview by default, set `"merge_repo": {"dry-run": true}` in
`~/.erwtensoep.json`. Use `--dry-run=false` for a real merge.

The command keeps destination versions and adds missing versions at their
original paths, including symlinks and their targets. It follows the source
index and skips unreferenced objects, index backups and unrelated files.
Repeating a completed merge leaves the destination index unchanged.
If a version ID represents conflicting metadata or different file contents,
the command stops before writing. This can happen when a same-size file
changes within a single timestamp second. Rename one of the paths in its
repository before retrying if you need to retain both versions.

Each distinct missing block is transferred at most once, even when multiple
files or versions use it. On the same filesystem, erwtensoep tries to make
a hard link. Removing a version through erwtensoep leaves the other
repository's link intact. Editing or corrupting the shared block in place
affects both repositories. Use `--copy_blocks` for independent local copies,
or set `"merge_repo": {"copy_blocks": true}` in `~/.erwtensoep.json`.
The flag affects new blocks only. S3 server-side copies remain enabled.
When a link or server-side copy is unavailable, erwtensoep copies the
compressed block directly.

Use `--verify-transfers` to check transferred blocks at the destination
before publishing the index. This adds read traffic and also checks hard
links and S3 server-side copies. Direct transfers validate the source bytes
as they are read.

The completed merge summary counts new versions, blobs and transferred blocks. The byte
count is the uncompressed size of those blocks, including links and
server-side copies. Actual disk use and network traffic can be much lower.
The merge trusts indexed block identities. Use `fsck -n` to check the full
data before merging a suspect repository or after an interruption.

### `ls [PATTERN...]`

List matching paths in sorted order with modification time and byte size.
A path with multiple saved versions has a suffix such as `(3 versions)`.
Naming a file directly offers a version choice. Use `--latest` to skip
the prompt. Directory and glob listings show the newest versions. With no
arguments, `ls` lists all paths.

```sh
erwtensoep -a @work ls --latest documents/notes.txt
erwtensoep -a @work ls 'documents/*.txt'
```

Use names relative to the archive root. `documents` matches the exact path
and its descendants. `documents/` selects only the descendants. A glob
matches the full path and `*` does not cross `/`. For directory-style
listings with `-l`, `-R` or `-a`, use [`ls` inside `cli`](#ls-path).

### `file PATH`

Read the latest version of one regular file in either archive format.
Give a literal path relative to the archive root, including the file name.
The command works in read-only repositories and in version 1 snapshots.
It skips version prompts and refuses directories and symlinks.

```sh
erwtensoep -a @work file photos/beach.jpg
erwtensoep -a @work file --json photos/DSC_0001.NEF
erwtensoep -a @work file music/track.mp3
erwtensoep -a @work --snapshot friday file --json videos/trip.mp4
```

The command verifies and decompresses **only the first data block**, at
most 1 MiB. It prints the archive path, detected type, full file size and
available metadata. The file stays in the archive.

| Format | Fields you may see |
| --- | --- |
| JPEG and TIFF, including Nikon NEF | Dimensions, camera make and model, lens, capture time, orientation, exposure, ISO and GPS coordinates from standard EXIF tags. |
| PNG, GIF and WebP | PNG and GIF dimensions, plus available EXIF fields in PNG or WebP. |
| MP3 | Common ID3 title, artist, album, date and track fields, plus sample rate and channel count when the audio header fits. |
| MP4, M4A and MOV | Container brand, creation time, duration, video dimensions, codecs and common iTunes or QuickTime tags. |

Some MP4 files store the movie header at the end. Large artwork can push
later MP3 tags into another block. In either case, `file` returns the fields
it could read. It skips embedded pictures and vendor-specific camera data.
An empty or unsupported file still gets a report. Missing paths and damaged
archive blocks produce an error. Metadata can include private details such
as a photo's location.

Use `--json` to write one JSON object to standard output. The fields are
`path`, `format`, `mime_type`, `size` (total bytes), `bytes_read` (uncompressed
bytes inspected), `partial` and `metadata`. A true `partial` means the file
continues beyond the first block. An empty `metadata` object means no supported
fields were found. The `file` configuration section accepts shared repository
settings. Select `--json` on each invocation.

### `cli`

Open the interactive archive shell at `/`. No positional arguments or
command-specific flags are accepted. Directory browsing shows the latest versions;
[`versions FILE`](#versions-file) lists every saved version of a file relative
to the current archive directory. Reopen the CLI to see changes made by another
process. The shell refreshes immediately after `ln`, `rm` or a
[`tombstone`](#tombstones-in-the-shell) operation. See the
[interactive reference](#interactive-command-reference).

### `mc`

Open two panels on the same repository in an interactive terminal. Each panel
starts at the archive root and keeps its own directory and selection.

```sh
erwtensoep -a /path/to/archive mc
erwtensoep -a /Volumes/S4/tmp/archive.DeepSpaceX.tar mc
```

| Key | Action |
| --- | --- |
| Tab | Switch panels |
| Up / Down, PgUp / PgDn, Home / End | Select an entry |
| Enter | Open a directory or view the newest version of a file |
| Backspace | Return to the parent directory |
| F1 or `?` | Show help |
| F2 or `i` | Show file metadata and links, saved version counts or recursive directory size |
| F3 or `v` | Show UTF-8 text. Scroll with the arrows or page keys. For large files, use `n` and `p` to change sections. |
| F5 or `r` | Restore the selected file, symlink or directory to a host directory |
| F6 or `m` | Move or rename |
| F7 or `t` | Place a tombstone, delete matching versions from all views and block future imports |
| F8 or `d` | Delete live versions and preserve snapshots |
| Esc | Close the viewer or cancel a dialog |
| F10 or `q` | Quit from the two-panel view |

For a regular file, **F2** shows the detected format and the same media
metadata as [`file PATH`](#file-path). It verifies and decodes only the first
data block of the latest version. If that block is unreadable, the panel
still shows the file details and links from the index.

Scroll down to **Other links to this blob** to see every other saved version
in the open archive view that shares the selected file's data. This includes
older versions at the same path, [hard links](#ln-source-destination) and
identical files that were deduplicated on import. Each row shows the path,
modification time, full version ID and whether the version is current or
older at that path. With `--snapshot`, the list covers that snapshot.
Selecting a symbolic link shows its target without following it.

For a directory, **F2** shows the uncompressed total in binary units and exact
bytes, for example `1.5 KiB (1,536 bytes)`. It counts the latest version of
each regular file in the directory and all subdirectories, including hidden
files. Each hard-linked path counts separately. Symlinks are excluded.

To restore an entry, select it in either panel and press **F5** or **r**.
Type a directory on the host and press **Enter**. Press **Esc** to cancel.
For example, selecting `/photos/trip/` and entering `~/Downloads` creates
`~/Downloads/trip/` with the newest version of each file, including hidden
files and subdirectories. Existing files are skipped. The status line
reports how many entries were restored or skipped. Both panels stay in place.
Use [`restore` in the shell](#restore-in-the-shell) to choose older versions.

To move an entry, navigate to the destination directory in one panel. Switch
back to the source panel, select the entry, and press F6. The destination is
prefilled with the other panel's directory and the original name. Edit the
absolute archive path to rename the entry. The parent directory must exist
and the new name must be unused.

Move and Delete show the number of affected paths and saved versions. The
confirmation defaults to Cancel. Use Tab to select the action and Enter to
confirm. A directory (marked `/`) includes all descendants. A symlink
(marked `@`) can be opened inside the archive. Moving or deleting a selected
link acts on the link itself and preserves its target text when moved. Other
links pointing to an old name may stop resolving after a move.

To place a [tombstone](#tombstone-commands), highlight a file, link or
directory and press **F7** or **t**. The dialog shows the number of distinct
versions and snapshots affected. **This permanently deletes all versions of
the path and everything below it, including in named snapshots.** Selecting
a link marks the link itself. If a file and directory share a name, selecting
either row covers both.

Press **Tab** to select **Tombstone**, then **Enter** to confirm. **Cancel**
is selected initially. **Esc** cancels. Both panels refresh after placement.
A panel inside a deleted directory returns to its nearest surviving parent.

Packed repositories, snapshot views and repositories opened with
`--read-only` support Info, View and Restore. Each archive edit acquires the writer lock.
If the index changes during a session, reopen `mc` before making more
changes. The `mc` configuration section accepts the usual archive and
storage settings.

### `mcp`

The [Codex plugin](../README.md#codex-plugin) starts `erwtensoep mcp` as
a local process over standard input and output. Run `make plugin` on the
machine where you will install it. The native executable goes into
`plugins/erwtensoep/bin/` and is excluded from Git. Codex copies the plugin
at installation. To update an existing local install after a plugin version
change, run `make plugin` and `codex plugin add erwtensoep@erwtensoep-local`
from the checkout. Restart the desktop app and open a new conversation.

#### Organize an archive

1. Ask Codex to “List the top level of my erwtensoep archive `@work` and
   show what is under `inbox`.” Use an absolute archive path, repository
   URL or configured `@name`. You can omit the archive for a configured default.
2. Ask “Preview organizing the files in `inbox` by year.” The skill proposes
   archive hard links by default. Review the mappings, then ask it to
   create the links. Each original stays in place with its full history.
3. To relocate all versions instead, ask “Preview moving `inbox/receipts`
   to `Finance/Receipts` and renaming `notes.txt` to `Projects/notes.txt`.
   Call the snapshot `before-sort`.”
4. Review the paths and version counts. Ask “Apply that move preview and
   compare the result with `before-sort`.” To inspect the old layout, ask
   to list `inbox` in that snapshot.

| Tool | Behavior |
| --- | --- |
| `list_archive` | List a `directory` or the root, including hidden entries. Set `recursive` for files and links throughout that subtree. |
| `read_text` | Return up to 8 KiB of the newest archived UTF-8 file. Symlinks are never followed. |
| `link_file` | Add one new path for a live regular-file version. Shares the data and keeps the original. Writes immediately. |
| `link_files` | Create all paths in the `links` array in one transaction. Return the number of links and the new generation. |
| `preview_moves` | Check up to 500 moves without writing. Return counts, the planned snapshot name and a one-use `preview_id`. |
| `apply_moves` | Apply exactly that preview in a single publication. An intervening repository change invalidates the preview. |
| `list_snapshots` | List saved generations, names and creation times. |
| `create_snapshot` | Capture a separate checkpoint using a new `name`. |
| `diff_snapshot` | Compare the newest versions in `snapshot` against the live tree or another snapshot named by `right`. Moves appear as removed and added paths. |
| `delete_snapshot` | Requires `name`, the saved `generation` and `confirm: true`. Data retained only by this snapshot may be permanently deleted. |

List and diff results include a total. Pass `next_offset` back as `offset`
to continue, with an optional `limit` up to 200. Both `list_archive` and
`read_text` accept `snapshot` to read historical data.

#### Hard links

For example, group a file under `Work` with `link_file` in either index format.

```json
{"archive": "@work", "source": "inbox/notes.txt", "destination": "Work/notes.txt"}
```

As with [`ln`](#ln-source-destination), the default is the latest version.
Set `version` to the source's `latest_version_id` from a live `list_archive`
result to link that exact version, or pass another full live ID or a
newest-first number as a string such as `"2"`. The result describes the new
file. Its version ID is path-specific and its history evolves independently.

For a [JSON batch](#batch-links), pass all link objects to `link_files` in
one call. The skill converts two-string pairs to objects. The MCP server
receives the array directly and does not open a host file.

```json
{
  "archive": "@work",
  "links": [
    {"source": "inbox/a.jpg", "destination": "Photos/a.jpg"},
    {"source": "inbox/b.jpg", "destination": "Photos/b.jpg"}
  ]
}
```

A link preview is a proposed list of paths. Both link tools write immediately
without an automatic snapshot. Check the live paths before retrying a failed call.

#### Moves and renames

Example arguments for `preview_moves` follow.

```json
{
  "archive": "@work",
  "before_snapshot": "before-sort",
  "moves": [
    {"source": "inbox/receipts", "destination": "Finance/Receipts", "directory": true},
    {"source": "notes.txt", "destination": "Projects/notes.txt"}
  ]
}
```

All paths are literal, relative to the archive root and have no trailing
slash. `directory: true` moves descendants and leaves any same-named file
alone. Missing parent directories are inferred. The batch rejects overlapping
selections, occupied or overlapping destinations and tombstoned targets.
Symlink targets are preserved, so moving a link or its target can break it.
The original host files stay in place. Importing them again can recreate the
old archive paths.

The server remembers the last eight pending previews for its lifetime.
After a restart or an expired preview, ask for a fresh preview. Version 1
captures all original versions in the same transaction as the moves. The
default name is `codex-before-gN` using the original generation number.
**Version 0 moves have no snapshot protection.** Use [migration](#migrate-source)
first if you need snapshots. To undo a move, inspect the saved layout and
preview the inverse move. For a separate copy, use [restore](#restore--o-directory-pattern)
with `--snapshot NAME` in the CLI.

#### Access and configuration

Tool results, including names and any text read, enter the Codex conversation.
The server opens existing repositories only. It uses the shared configuration
and optional `mcp` section in `~/.erwtensoep.json` at startup. Use
`"mcp": {"read-only": true}` there to disable all edits. Packed archives and
read-only names allow browsing. The tools do not expose shell commands,
file removal, tombstones or extraction to the host.

To limit the server to one repository, launch it with `-a`. For example,
the following commands show two possible client launch configurations.

```sh
erwtensoep mcp -a @work --read-only
erwtensoep mcp -a @private --password-file /private/path/to/password
```

For the bundled plugin, set these arguments in `plugins/erwtensoep/mcp.json`
and the compatibility file `plugins/erwtensoep/.mcp.json` before installation.
For example, set `args` to `["mcp", "-a", "@work", "--read-only"]`.
Use a password file outside the plugin and repository for encrypted archives.
The server cannot prompt for passwords. For S3, use noninteractive credentials
available to the server process.

### `restore -o DIRECTORY PATTERN...`

Restore matching files and symlinks, choosing one saved version per path when
multiple versions exist. `--latest` uses the newest versions without asking.
`-o` / `--output-dir` is required unless configured. At least one pattern is
required. No matches is
a successful operation that restores nothing.

A plain name selects the exact file or symlink when it exists; otherwise it
selects descendants. A trailing `/` selects descendants only. Globs match full
archive-relative paths and do not cross `/`. Selecting both a file and any of
its descendants fails before prompting or writing output. See
[files and directories with the same name](#files-and-directories-with-the-same-name).
Choices are collected before any files are written; Enter skips a file and `q`
or unanswered EOF cancels the operation. Choose `--overwrite=replace`,
`--overwrite=skip` or `--overwrite=error` to handle existing destinations.
The default is `replace`. There is no overwrite prompt or dry-run flag.
See the [restore task](#restore-selected-files-or-directories).

### `rm PATTERN...`

For each matching path with multiple saved versions, show a numbered table and
ask which versions to remove. The choices and cancellation behavior are the
same as [interactive `rm`](#rm-path). Single-version paths are selected
automatically. `--all-versions` selects every version without the chooser.
After selection, print a summary and ask `Proceed with removal? [y/N]:`.
Only `y` or `yes`, case-insensitively, confirms. Declining returns an error;
no matches or no selected versions prints a message and succeeds. At least one
pattern is required.

Matching uses the same path-selection rules as `restore`: a plain name selects
the exact file or symlink if it exists, otherwise its descendants. A trailing
`/` selects descendants only. Globs match full archive-relative paths without
crossing `/`. Unlike restore, removal permits selecting both a file and its
descendants together (for example, `rm a a/`). Only the selected versions are
removed. There are no `-r`, `-f`, `-i`, or `-v` options on this top-level command;
those belong to interactive `rm`. See
[removing a collision](#removing-a-collision-with-top-level-rm).

### `stats`

Report paths, versions, unique referenced blobs and blocks, storage savings,
and block reuse. No positional arguments or command-specific flags. All saved
versions contribute, including older versions. See the
[statistics explanation](#measure-sharing-and-compression).

### `verify`

With no snapshot selected, verification covers live and snapshot data.
With `--snapshot NAME` it checks just the selected view.

Check stored blocks, blob descriptors, and entry records against the loaded
superblock. By default, fully decompress objects to check gzip integrity.
Version 1 also checks SHA-256 object IDs and descriptor structure.
Both full and shallow checks validate the manifest and its segments.
`--workers N` limits concurrent object reads and decompressions (default 1).
It has no effect on a shallow check.
`--shallow` skips decompression and only checks object presence and index
membership. If configured as shallow, `--shallow=false` requests the full check.

Progress is printed without a verbosity flag. Missing, unreferenced, or corrupt
objects are reported, and the command exits nonzero on failure. Use `fsck`
for physical layout checks, recovery and repairs, or if the index fails to load.

### `compare [LEFT] RIGHT`

Compare the physical storage of two repositories. This includes ciphertext
and snapshot catalogs. The command needs no repository password and rejects
`--snapshot`. Independently encrypted copies differ even with identical files.
Each side accepts a [repository name](#named-repositories) such as
`@deepspace`, a bare directory or tar file, or a repository URL
(`file:///`, `tar:///`, `tgz:///`, `zip:///`, `s3://` or `azure://`). For ZIP files,
use `zip:///path/to/repo.zip` or select the `zip` backend explicitly.
The temporary `memory://` backend has no stored repository to compare.
Supply both locations as arguments, or select `LEFT` with `-a` /
`--archive-dir` or configuration and provide only `RIGHT`. Do not provide both
a positional left location and `-a`.

```sh
erwtensoep compare -v /Volumes/S4/archive.DeepSpaceX tar:///Volumes/S4/tmp/archive.DeepSpaceX.tar
erwtensoep -a /path/to/archive compare /path/to/other-archive
erwtensoep compare --shallow first.tar second.tar.gz
erwtensoep compare @work zip:///backups/work.zip
erwtensoep compare /path/to/archive s3://bucket/backup \
  --endpoint-url https://s3.us-east-1.amazonaws.com --region us-east-1
```

| Option | Meaning |
| --- | --- |
| `--shallow` | Compare names, types, sizes and symlink targets without hashing file contents. Same-sized changes will not be detected. |
| `-v`, `--verbose` | Print scan progress to stderr about every two seconds, with comma-separated path counts and file bytes scaled in binary units (Ki, Mi, Gi, Ti). |
| `--tar-prefix PREFIX` | Remove this enclosing directory from packed member names on either side. Use `.` for no prefix. By default the first member of each input determines its prefix. |
| `--left-tar-prefix PREFIX` | Override `--tar-prefix` for the left input only. |
| `--right-tar-prefix PREFIX` | Override `--tar-prefix` for the right input only. |
| `--storage-backend BACKEND` | Select the left backend from `auto`, `local`, `tar`, `tgz`, `zip`, `s3` and `azure`. |
| `--right-backend BACKEND` | Select the right backend; defaults to `auto` independently of the left. |
| `--endpoint-url URL`, `--region REGION` | Override the configured server and signing region for both S3 inputs. |
| `--right-endpoint-url URL`, `--right-region REGION` | Override the S3 endpoint and signing region for the right input. |

Each S3 input independently resolves its [server, signing region and
credentials](#configure-s3-by-bucket). Azure uses the [account settings](#use-azure-blob-storage)
for each input. Comparison requires only
list and read permissions. For local files without a conventional extension,
select the format explicitly with a URL or a backend flag.

Auto-detection accepts `archive-name/blocks/...` and unwrapped `./blocks/...`
or `blocks/...`. A leading directory other than `blocks`, `blobs`, or `entries`
is assumed to wrap the repository. For ambiguous layouts or multiple enclosing
directories, specify `--tar-prefix` or the individual side's prefix flag.
Members outside the selected prefix are errors rather than silently excluded.

Every physical file participates, including all saved entry, blob and block
objects, unindexed or oddly placed files, old superblocks, and backups. The
command does not load or validate the superblock and does not compare restored
source files. Full mode compares SHA-256 hashes of the exact stored bytes:
recompressing an object can produce a difference even if its decoded data is
unchanged. Use `fsck -n` separately to validate internal archive integrity.

Directory records (including empty directories), permissions, ownership,
timestamps, and extended attributes are ignored. A file opposite a directory
is reported as present only on the file's side. Symlinks are compared by their
literal target and never followed. Tar hard links resolve to the contents of
their regular-file target, including forward references. Duplicate file paths
and unsupported special members are reported as discrepancies. Unsafe member
paths, invalid hard links, truncated payloads, gzip checksum failures, and
non-padding data after the tar end marker fail the check.

Output lists `[left only]`, `[right only]`, and `[different]` paths, plus
side-specific duplicate or unsupported member reports, followed by counts and
the comparison mode. Exit status is zero only for a completed
comparison with no discrepancies; a shallow success explicitly says file
contents were not checked. Files are never extracted, repaired, or changed,
and missing inputs are never created. Keep both inputs idle throughout the check.

The progress `paths` count measures visited physical filesystem entries, tar
members, or cloud objects on the named side; it resets when the other side starts.
It includes directory records where present, so it can exceed the final file
count. It does not count original source paths or saved file versions in the
superblock. File bytes are the accumulated regular-file payload sizes, scaled
in binary units; tar hard-link aliases do not add payload bytes.

Full mode reads every regular file on both sides, including unmatched files.
Plain tar payloads can be skipped by seeking in shallow mode; gzip inputs still
require decompression. Shallow S3 or Azure comparison uses listed sizes without
downloading objects. Azure skips the reserved empty lease blob. Cloud keys retain their exact physical layout, including
unindexed or misplaced objects; only current objects under the selected prefix
are compared. Large repositories can take substantial time even in shallow
mode because all directory entries, tar headers, and cloud listings must be visited.

Small comparisons keep file metadata in memory. Larger comparisons sort
batches in private temporary files. Allow about 49 bytes per file plus
the length in bytes of its path and link target, for each side that spills
to disk. Set `TMPDIR` to a trusted directory with sufficient free space
if necessary. The temporary files contain metadata and fingerprints only.
They are unlinked immediately after opening and released when the command
closes them. Tar hard links also require memory for aliases and targets.
A temporary storage error fails the check.

### `recover`

Choose one mode. Both `--list-indexes` and `--list-locks` work on read-only repositories.

| Command | When to use it |
| --- | --- |
| `recover` | Finish cleanup after an interrupted write. The active index stays in place. |
| `recover --list-locks` | Inspect [S3 writer claims](#s3-writer-claims) or [Azure leases](#azure-writer-leases) without making changes or opening the index. |
| `recover --release-lock CLAIM` | Release a stopped S3 writer's exact claim and run journal recovery. |
| `recover --list-indexes` | Inspect the active index and backup generations without changing them. |
| `recover --restore-index NAME` | Validate a backup and replace the active index with it. |

#### Automatic recovery during merges

By default, `merge` and `merge_repo` finish an interrupted write under
the destination's writer lock before importing any data. To stop when
there is an unfinished transaction and leave it for manual recovery,
use `--no-auto-recover`.

```sh
erwtensoep -a @work merge --no-auto-recover "$HOME/backup-source"
erwtensoep -a @main merge_repo --no-auto-recover @offsite
```

To disable automatic recovery for directory or tar imports, add this setting
to `~/.erwtensoep.json`.

```json
{
  "merge": {"auto-recover": false}
}
```

Use the same setting under `merge_repo` for repository imports. To enable
recovery for a single run, pass `--auto-recover`. The older spelling
`--auto-recover=false` also disables recovery. Use only one recovery flag
per command. A `--dry-run` always leaves the journal untouched.

Recovery uses the active index to decide which objects to remove. If it
cannot verify the journal or complete cleanup, the merge stops. Automatic
recovery never restores a backup index. It can release [verified stale S3
claims](#s3-writer-claims) left by a previous process on this machine.
`--no-auto-recover` disables both automatic claim release and journal replay.

#### Interrupted writes

The merge byte count and file error count describe source processing.
The superblock timing includes failed attempts. Check the command's exit
status to determine whether it finished successfully. With the default
`--sb-write-threshold` of 1,000,000,000 bytes, a smaller directory merge
can reach the end of the source before attempting its first index update.

If S3 rejects the update with `412 PreconditionFailed`, erwtensoep reads
the index again. A message saying `previous index still active` means
that the latest transaction did not commit. Earlier successful checkpoints
remain available. Keep the source files and rerun the merge after cleanup.
If you see `rollback incomplete`, leave the journal in place for recovery.

Use this command when erwtensoep reports an unfinished transaction after
a crash, failed cleanup or uncertain index update. First confirm that the
previous writer has stopped and storage is accessible. Then run

```sh
erwtensoep -a /path/to/archive recover
erwtensoep -a /path/to/archive fsck -n
```

The active index determines the outcome. If publication never happened,
recovery removes only the new objects recorded for that transaction. If
publication succeeded, it finishes the pending deletions. It never replaces
the active index. A second run after success is harmless. If the index
matches neither recorded state, recovery stops and retains the journal and
objects for inspection. Keep a copy before attempting manual repairs.

A local writer lock disappears when its process exits. On S3, check
[writer claims](#s3-writer-claims) if recovery reports another writer.
On Azure, check the [blob leases](#azure-writer-leases).
Journal recovery requires write access.

S3 and Azure writers record batches of new object keys before uploading or copying
the objects. This happens automatically with both archive formats. Each
batch belongs to the current transaction. A merge checkpoint starts a
fresh transaction, so earlier checkpoints remain committed.

After an interruption, `recover` reads the recorded batches and checks the
active index and snapshots. It can safely replay a batch even when only
some uploads finished. Rollback and recovery group up to 1,000 deletions
per request on S3 services that support it and up to 256 on Azure. If a request only partly
succeeds, rerun `recover` after resolving the error. The reported count
includes recorded keys whose uploads never finished. If a required batch
is missing or damaged, recovery stops before deleting data. Preserve the
journal and its batch objects while investigating the failure.

Older S3 journals work with the same command. If an older writer stopped
before recording its final publication plan, `recover` has to list the
archive objects and check their ownership metadata individually. This can
take a long time on a large archive. Use `fsck -n` afterward to identify
any remaining problems, including incomplete repairs of a damaged index.

#### Azure writer leases

A writer leases the empty `.erwtensoep-azure-lock` blob in the repository
prefix and the active index when it already exists. The control blob stays
in place after release. Its presence alone does not indicate an active writer.
To see active leases without modifying the repository, run

```sh
erwtensoep -a @home-azure recover --list-locks
```

One writer can hold both leases. Erwtensoep renews them during long operations
and stops writing if renewal fails. If a writer crashes, allow up to 60 seconds
after the last renewal for the leases to expire. Leave the control blob in
place. `--release-lock` applies only to S3.

After the leases expire, rerun `merge` or `merge_repo` for automatic journal
recovery, or run `recover` followed by `fsck -n`. Keep `.erwtensoep.transaction`
and `.erwtensoep-transactions/` intact until recovery finishes.

#### S3 writer claims

To see which process holds an S3 archive, run

```sh
erwtensoep -a s3://bucket/archive recover --list-locks
```

The listing shows the claim ID and status. New claims also show the
hostname, PID, operation, creation time, last heartbeat, boot identifier
and process start value. Times are in UTC. This command works without the
archive password. Anyone who can read the claim objects can see these
details, even for encrypted archives.

On Linux and macOS, plain `recover` and merges with automatic recovery
enabled can reclaim a stopped local writer. Use the same machine, local
account, cache directory and S3 endpoint as the original backup. Writers
attempt to refresh their heartbeat every 30 seconds. An old timestamp
alone never authorizes release. When recovery releases a claim, the
progress report includes its ID.

| Status | What to do |
| --- | --- |
| `active` | The original process still exists. Wait for it to finish. |
| `recent` | The process is gone but its last heartbeat is less than 60 seconds old. Retry after the grace period. |
| `stale` | The local lock is free, the previous process is gone or the machine rebooted, and the local record confirms no outstanding writes. Retry the merge or run `recover`. |
| `remote` or `legacy` | The claim belongs to another machine or an older writer that saved only its ID. Check the original host before manual release. |
| `unconfirmed` | An S3 request may still be in progress. Confirm that the provider has finished processing it before manual recovery. |
| `unknown` | Local evidence is unavailable, inconsistent or locked. Check the original host and account. |
| `invalid` | The claim is malformed. Preserve it for inspection. Automatic and manual release both refuse it. |

Keep the local writer records in the operating system's user cache
under `erwtensoep/writers/`. When backing up your home directory, `merge`
skips the active archive's writer directory. Clearing this cache can prevent
automatic recovery. Hosts with unavailable process identity or local
records still use S3 claims and require manual confirmation.

**Release a claim manually only after confirming that the original writer
has stopped and all its requests have finished.** A paused or disconnected
client can resume and cause data loss. Substitute the exact ID from the
listing for `CLAIM`. The command refuses to override a held local writer lock.

```sh
erwtensoep -a s3://bucket/archive recover --release-lock CLAIM
erwtensoep -a s3://bucket/archive fsck -n
```

#### Inspect or restore an index

Inspect available indexes first. A listed generation can still have missing
objects. Before replacing a damaged index, make an independent copy of the
repository and resolve any unfinished transaction. Choose an available backup
explicitly. This example restores the previous generation.

```sh
erwtensoep -a @work recover --list-indexes
erwtensoep -a @work recover --restore-index previous
erwtensoep -a @work verify
```

The choices are `previous`, `fsck`, `rebuilt` and `recovery`.
`--restore-index` checks all referenced objects, including snapshots, before
replacing the active index. It saves a readable current index as `recovery`.
**Restoring an older generation can hide newer changes.**

Ordinary writes save the previous index as `superblock.json.gz.bak`.
Repairs use `superblock.json.gz.fsck.bak`. These files contain metadata
only. A version 1 backup also needs the segments named by its manifest.
Restoring an old index cannot bring back deleted blocks. Encrypted objects
are authenticated under their storage names. Renaming an encrypted index
backup or rebuild candidate to the live name will fail authentication.
Keep a complete backup with the original paths.

### `fsck`

Read the superblock, inventory storage, and independently validate all stored
blocks, blobs, and entries. No positional arguments are accepted.

When you open a repository, Erwtensoep checks its index for malformed records,
incorrect IDs, missing references and inconsistent sizes. If a command refuses
to open a damaged index, run `erwtensoep -a ARCHIVE fsck -n` to inspect the
stored objects without making changes. An unsupported format version stops
even `fsck -y`. Use a release that understands that format.

| Option | Meaning |
| --- | --- |
| `-n`, `--no` | Check only, without asking for or applying repairs. |
| `-y`, `--yes` | Print the report and apply repairs without asking for confirmation. |
| `-v`, `--verbose` | Show scan progress on stderr. |

`-n` and `-y` are mutually exclusive. Without either, discrepancies are listed
with proposed actions, followed by a confirmation prompt. Declining or EOF
makes no changes. An already consistent archive needs no confirmation.
These flags control repair confirmation only. An encrypted cloud credential still
requires the [configuration password](#config-encrypt).

Verbose progress includes completed/total objects and percentage done for each
phase, such as `Checking blocks: 500/1000 objects (50.0%)`. The directory
inventory initially shows `counting...`; percentages become available once
totals are known. Updates occur at phase changes and about every two seconds
while objects are checked. These are object-count percentages per phase, not
an overall time estimate or repair progress. Empty phases report 100%.

Repair follows these rules:

- Remove corrupt entries, blobs, and blocks. Remove any blob with a missing or
  corrupt block, and entries referring to an unusable or missing blob.
- Use valid disk records to reconstruct the index. Recreate a missing entry
  record from valid indexed metadata when its blob is usable; do not resurrect
  a corrupt on-disk entry record from the index.
- Recover each valid blob without surviving entries as
  `lost+found/<blob-hash>`, adding a numeric suffix if necessary. New entries
  use mode `0600`, unknown owner/group, and the recovery time. If `lost+found`
  itself is an archived file or symlink, repair is blocked until resolved.
- Remove blocks unused by surviving blobs, invalid objects in the storage
  layout, and empty storage directories, recursively. Physical storage
  symlinks are removed as links, never followed.
- Rebuild and rewrite the complete superblock.

Before repair, the original index, if present, is saved as
`superblock.json.gz.fsck.bak`. This is an index backup, not a backup of removed
file data. The command aborts if the index changed after inspection. I/O and
permission errors abort checking rather than treating unreadable data as
corrupt. A repair can fail after making some changes; read the error and check
again after resolving it.

Exit status is zero for a consistent archive or completed repair, and nonzero
for unrepaired discrepancies, an unsuccessful check, or an incomplete repair.
Thus `fsck -n` finding a problem is expected to exit nonzero.

### `rebuild`

Scan stored blob and entry descriptors and write a reconstructed index to
`ARCHIVE/rebuilt_superblock.json`. Despite its name, that file is gzip-compressed.
The active `superblock.json.gz` is not replaced. No arguments or additional
options are accepted.

Rebuild checks the stored entry and blob records, their references and the
original lengths in block headers. If a check fails, it reports the damaged
object and leaves any previous rebuild output in place. Use `fsck -n` to
verify the contents of every block. Keep the archive idle while rebuilding.

### `hello`

Print `Hello World!`. This smoke-test command does not require an archive.

### `recipe`

Print a recipe for Dutch pea soup. No arguments or archive are required.

### `help [COMMAND]`

Use `--help` at any level without selecting a repository.

```sh
erwtensoep --help
erwtensoep merge --help
erwtensoep snapshot create --help
```

The `help` subcommand prints general help or accepts a command and optional
subcommand. It requires a repository setting. If you have no default, use
`-a memory://` to supply a temporary one.

```sh
erwtensoep -a memory:// help
erwtensoep -a memory:// help snapshot create
```

### `completion SHELL`

Generate a completion script for your host shell. Each command writes to
standard output and leaves your shell startup files unchanged. The examples
use a temporary repository setting so they work without a configured default.

| Shell | Generate a script in the current directory |
| --- | --- |
| Bash | `erwtensoep -a memory:// completion bash > erwtensoep.bash` |
| Zsh | `erwtensoep -a memory:// completion zsh > _erwtensoep` |
| Fish | `erwtensoep -a memory:// completion fish > erwtensoep.fish` |
| PowerShell | `erwtensoep -a memory:// completion powershell > erwtensoep.ps1` |

All four accept `--no-descriptions` to omit descriptions. For installation
instructions, run `erwtensoep completion SHELL --help`, replacing `SHELL`
with the shell name. The [interactive shell](#interactive-command-reference)
already completes command names and archive paths.

## Interactive command reference

Start the shell with `erwtensoep -a @work cli`. Enter one command per line.

| Task | Shell commands |
| --- | --- |
| Navigate | [`cd` and `pwd`](#cd-dir--and-pwd) · [`ls`](#ls-path) |
| Inspect files | [`versions`](#versions-file) · [`file`](#inspect-media-in-the-shell) · [`cat`](#cat-file) · [`more`](#more-file) · [`du`](#du-path) |
| Copy to the host | [`restore`](#restore-in-the-shell) |
| Edit the archive | [`ln`](#link-a-version-in-the-shell) · [`rm`](#rm-path) · [`tombstone`](#tombstones-in-the-shell) |
| Get help or leave | [`help`, `exit` and `quit`](#help-command-exit-and-quit) |

Use `versions FILE` for versions in the open view. To include versions held
only by other snapshots, run [`history PATH`](#history-path) from your host shell.

### Paths, quoting, completion, and history

Inside `cli`, `/` is the archive root; relative paths start at the current
directory. `.` and `..` work as usual. Symlinks, including absolute targets,
resolve within the archive. Symlink loops produce an error. When a file and
directory share a name, `a` selects the file and `a/` selects the directory;
`cd a` enters the directory. See the detailed
[collision rules and examples](#files-and-directories-with-the-same-name).

Single/double quotes and backslash escapes protect spaces or literal glob
characters. Unquoted `*`, `?`, and `[...]` expand against archive paths. Hidden
names need an explicit leading dot. For example, `cat *.txt` expands a glob,
while `cat '*.txt'` requests a file literally named `*.txt`. This differs from
quoting a pattern passed through the host shell to top-level `ls`, `rm`, or `restore`.

Short options can be combined. Use `--` before operands beginning with `-`.
There are no pipes, redirections, variables, host commands, or command chaining;
enter one command per line.

Tab completes command names and archive paths. A unique command or file adds a
space; a directory adds `/`. Ambiguous completion extends the common prefix
or lists matches. `cd` completes directories only. Completion supports quoted
names and symlinked directories. `file`, `ln`, `restore`, `rm` and `versions` complete symlinks
without adding `/`.

Up/Down recalls the last 100 commands, shared across archives and CLI sessions.
Down past the newest entry restores the unfinished line. Left/Right and
Backspace edit it. Blank lines and consecutive duplicates are omitted. History
is saved after input to `~/.erwtensoep_history`, a JSON array with owner-only
permissions. Concurrent history writers merge their new commands using a
separate `.erwtensoep_history.lock` file. This lock protects history only.

Close CLI sessions before deleting the history file to clear it. History errors
produce a warning; in-memory history remains available and saving is retried.
Removal confirmations and all version selections are not commands and are not saved.

When input or output is not a terminal, interactive editing and paging are
disabled and commands are not saved in history. You can feed command lines
through stdin, but prompts and diagnostic output remain; this is not a raw file
export or machine-readable interface. A command error returns to the prompt
and does not by itself give the CLI process a failing exit status.

### `cd [DIR|-]` and `pwd`

`cd` without an argument returns to `/`; `cd -` returns to the previous
directory and prints it. `pwd` prints the current path.

Both accept `-L` / `--logical` (the default) and `-P` / `--physical`. Logical
navigation retains a symlink's path; physical navigation resolves it before
handling `..`. `pwd -P` prints the resolved path. `-L` and `-P` cannot be combined.

### `ls [PATH...]`

List the current directory by default, sorted by name, one entry per line.
Explicit file operands offer version selection; `--latest` chooses the newest
without prompting. Directory listings, including `-R`, show newest versions.
Files and symlinks with multiple saved versions have a count appended, such as
`notes.txt (3 versions)`. This also appears in long and recursive listings.
For symlinks, the count describes the link's own versions. Single-version
entries and inferred directories have no count suffix. Use `versions FILE`
to inspect the saved versions.

| Options | Effect |
| --- | --- |
| `-a`, `--all` | Include hidden entries and `.` / `..`. |
| `-A`, `--almost-all` | Include hidden entries without `.` / `..`. |
| `-l`, `--long` | Show mode, owner, group, size, time, and symlink target. |
| `-h`, `--human-readable` | Format sizes in binary units. |
| `-R`, `--recursive` | List subdirectories recursively. |
| `-d`, `--directory` | List directories themselves rather than contents. |
| `-F`, `--classify` | Add `/` for directories, `@` for links, `*` for executables. |
| `-t`, `--time` | Sort by newest modification time first. |
| `--latest` | Use newest versions for file operands without asking. |
| `-S`, `--size` | Sort largest first; overrides `-t`. |
| `-r`, `--reverse` | Reverse sorting. |
| `-1`, `--one-per-line` | One entry per line, already the default. |

Inferred directories display synthetic metadata: read-only directory mode,
unknown owner/group, size zero, and no modification time.

### `versions FILE`

List every saved version of one file, resolving its name from the current
archive directory. Absolute archive paths and paths through subdirectories also
work. For example:

```text
erwtensoep:/ cd documents
erwtensoep:/documents/ versions notes.txt
erwtensoep:/documents/ versions -hr "meeting notes.txt"
```

Each row shows the entry's version ID, saved modification time (including
timezone and fractional seconds when present), logical size in bytes,
permissions, and archive path. Versions appear in the
[same order as the version chooser](#understand-archive-paths-and-versions),
starting with the latest source-file modification time. Versions with
shared contents still get separate rows.

| Options | Effect |
| --- | --- |
| `-h`, `--human-readable` | Format sizes in binary units. |
| `-r`, `--reverse` | Reverse sorting to show oldest versions first. |

Use `help versions` or `versions --help` inside the CLI to see usage and flags.

A final symlink shows its own saved versions and each target; intermediate
symlinks are resolved inside the archive. `versions a` lists the file history
even when a directory `a/` also exists. `versions a/` explicitly selects the
directory and produces an error. Exactly one operand
is required after glob expansion. This command only displays metadata; it does
not change the archive or select a version for another command. File commands
present their own numbered chooser when needed.

### Inspect media in the shell

Use [`file [--json] PATH`](#file-path) with a path relative to the current
archive directory or an absolute archive path. The shell resolves intermediate
directory symlinks and requires one file after glob expansion.

```text
erwtensoep:/ cd photos
erwtensoep:/photos/ file "First day.jpg"
erwtensoep:/photos/ file --json /videos/trip.mp4
```

### `cat FILE...`

Stream and concatenate archived file contents. At least one file is required.
Choose one saved version per file when prompted, or use `--latest` to select the
newest automatically. Enter skips a file and `q` cancels before any contents are
printed. A versioned symlink is selected before following its saved target; a
versioned target then gets its own choice. Repeated paths or aliases reuse the
same choice within a command. If a file and directory share the path, `cat a`
reads the file and `cat a/` rejects the directory.

| Options | Effect |
| --- | --- |
| `-n`, `--number` | Number all lines. |
| `-b`, `--number-nonblank` | Number nonempty lines; overrides `-n`. |
| `-s`, `--squeeze-blank` | Suppress repeated empty lines. |
| `-E`, `--show-ends` | Display `$` at line endings. |
| `-T`, `--show-tabs` | Display tabs as `^I`. |
| `--latest` | Use newest versions without asking. |

### `more FILE...`

Page through file contents. `-n N` / `--lines N` or `-N` sets the page length;
`+N` begins at line N. `-s` / `--squeeze-blank` suppresses repeated empty lines.
The default page length follows terminal height when available. Lengths and
starting lines must be positive.
Version selection and `--latest` work as for `cat`; choices are collected before
paging starts. Pager keys are separate from version-selection answers.

Space advances a page, Enter advances one line, and `q` stops. Without terminal
input and output, contents are printed without paging.

### `du [PATH...]`

Show uncompressed logical usage, defaulting to the current directory. Hidden
descendants are counted, symlink targets are not followed, and every pathname
counts separately even if its data is shared. Symlinks contribute their saved
size; inferred directories contribute zero bytes of their own.
Choose one version of each file with multiple saved versions, including hidden
descendants. Enter skips that file and excludes its size; `q` cancels before
printing totals. Use `--latest` to calculate newest-version usage without asking.

| Options | Effect |
| --- | --- |
| `-s`, `--summarize` | Show only each operand's total. |
| `-a`, `--all` | Show individual files as well as directories. |
| `-h`, `--human-readable` | Format sizes in binary units. |
| `-b`, `--bytes` | Exact byte counts. |
| `-k`, `--kilobytes` | 1024-byte units, the default. |
| `-m`, `--megabytes` | 1048576-byte units. |
| `-c`, `--total` | Add a grand total across operands. |
| `-d N`, `--max-depth N` | Limit displayed depth relative to each operand. |
| `--latest` | Use newest versions throughout the selected directories without asking. |

Directory totals include deeper descendants even when display depth is limited.
Numeric units round up after summing bytes. `-s` conflicts with a depth other
than zero. Overlapping operands contribute separately to the grand total.

### Restore in the shell

Use `restore [--latest] PATH` with one archive file, symlink or directory.
The shell asks which version to use for each path with multiple versions.
Enter skips that path and `q` cancels the operation. Use `--latest` to go
straight to the host directory prompt.

```text
erwtensoep:/ cd documents
erwtensoep:/documents/ restore --latest "meeting notes.txt"
Host directory (skip existing paths, Enter cancels): ~/Recovered files
```

This writes `~/Recovered files/meeting notes.txt`. Type the host directory
as a single line, including any spaces, without quotes. A blank line cancels.
Relative destinations start in the host directory where you launched
Erwtensoep. The prompt also accepts absolute paths, `~` and `~/...`.
The destination is created if needed.

Both the shell and [F5 in the file manager](#mc) place the selected name
directly under the destination. Directories include all descendants. In the
shell, `restore /` puts the archive root's contents in the destination.
A selected symlink is recreated with its saved target text. A relative link
can point somewhere different after a restore.

Existing directories can receive new files. Existing files and symlinks are
skipped, and restore refuses to follow symlinks in the restored tree's parent
paths. If a restore fails partway through, completed files remain in place.
For full archive paths or a different overwrite policy, use the
[standalone restore command](#restore--o-directory-pattern).

### Link a version in the shell

Use [`ln SOURCE DESTINATION`](#ln-source-destination) with the same
`-v` or `--version` selector as the top-level command. Relative paths start
in the current archive directory. Intermediate directory symlinks resolve
inside the archive. Quote literal glob characters in either path.

```text
erwtensoep:/ cd projects
erwtensoep:/projects/ versions notes.txt
erwtensoep:/projects/ ln -v 2 notes.txt "/saved/earlier notes.txt"
```

Use the default order of `versions FILE` to count from the newest version,
or pass its full ID. The new entry is immediately available in the shell.

For [batch links](#batch-links), `ln --batch links.json` opens a local file
relative to the process's working directory. The paths in the JSON always
start at the archive root, even after `cd`. The shell refreshes once after
the whole batch commits.

### `rm PATH...`

Remove saved versions of selected paths. When a path has multiple versions,
show a numbered table with version IDs, modification times, sizes, permissions,
and symlink targets, newest first. Enter one or more numbers separated by spaces
or commas (`1,3`), inclusive ranges (`2-4`), or `all`. Combinations such as
`1,3-5` work; duplicates are ignored. Invalid selections prompt again without
removing anything. Numbers refer to this displayed list, not permanent IDs.

Enter alone skips the current path; `q` or EOF without an answer cancels the
entire command. All choices are collected before any deletion, including for
recursive removal. Unselected versions remain available. If the newest is
removed, directory browsing and `--latest` operations use the newest remaining
version. Other file commands still offer a choice when multiple versions
remain. A path disappears when its last saved version is removed.
Single-version paths are removed immediately unless `-i` is specified.

| Options | Effect |
| --- | --- |
| `-r`, `-R`, `--recursive` | Remove directories and their descendants, including hidden files. |
| `--all-versions` | Select every saved version without the version chooser. |
| `-i`, `--interactive` | Also confirm single-version paths or `--all-versions` removals; choosing versions already confirms that selection. |
| `-f`, `--force` | Ignore missing paths and remove all versions without prompts. |
| `-v`, `--verbose` | Print removed paths and the remaining count after partial removal. |

The last `-f` or `-i` wins, including in combined flags. Force does not suppress
other errors. Root, `.` and `..` operands are refused. Final symlinks are
removed themselves; a trailing slash on a final symlink is rejected unless it
selects a separate inferred directory at that name. Intermediate
symlinks are resolved inside the archive, and recursion does not traverse
symlink targets. If removal empties the current inferred directory, the prompt
moves to its nearest surviving ancestor.

### Tombstones in the shell

Use `tombstone add PATH...` or its shorter form `tombstone PATH...`.
The following example previews a directory, marks it after confirmation,
then lists the archive's markers.

```text
cd /projects
tombstone add --dry-run cache
tombstone add cache
tombstone list
```

**Placement permanently deletes every version of each path and its
descendants from the live archive and all snapshots.** The marker blocks
future imports. The shell shows the resolved paths and asks once for the
whole selection. Answer `y` or `yes` to confirm. Press Enter to cancel.
`-y` or `--yes` skips confirmation. `--dry-run` reports counts without
changing the archive or prompting.

Relative paths start in the current directory. Use `/` at the beginning
for a path from the archive root. Intermediate directory links resolve
inside the archive. A final link is marked directly. Both `a` and `a/`
include the exact name and all descendants. The root and operands ending
in `.` or `..` are refused. You can also mark paths absent from the live view.

Unquoted globs expand against the current archive. Quote literal special
characters, as in `tombstone add 'report[1].txt'`. Use `tombstone add -- -draft`
for a leading dash and `tombstone add list` for a file called `list`.

`tombstone list` (alias `tombstone ls`) prints paths relative to the archive
root and works in read-only sessions. To [remove a marker](#tombstone-remove-path)
or [export rules](#tombstone-export-directory), use the host command line.

### `help [COMMAND]`, `exit`, and `quit`

`help` lists commands; `help COMMAND` shows the command's options. `exit`,
`quit`, or EOF leaves the shell. `exit` and `quit` take no arguments.

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| `archive-dir is required` | Supply `-a` or configure `archive-dir` in `~/.erwtensoep.json`. |
| `unknown repository` | Check the spelling under `repositories` in `~/.erwtensoep.json`. Use `./@name` for a literal relative path. |
| Azure `ContainerNotFound` | Create the container first and check the account, container and service endpoint. |
| Azure HTTP 403 | Check blob data permissions, the selected credential, SAS scope and expiration, and storage account network rules. |
| Azure writer busy | Run `recover --list-locks` and allow a stopped writer’s leases to expire before retrying. |
| S3 endpoint is required | Set `server` for the bucket in `s3-buckets`, set a shared `endpoint_url`, or pass `--endpoint-url`. |
| S3 signing or access error | Check the bucket's `server`, `region` and `credentials`, the default AWS variables and bucket permissions. |
| S3 removal does not reduce provider usage | Check retained object versions and lifecycle/retention settings; erwtensoep removes current objects, not historical provider versions. |
| Files appear under unexpected paths | Source roots are stripped during merge; multiple sources share one namespace. |
| A tar source expands instead of being stored as a file | Explicit `.tar`, `.tar.gz`, and `.tgz` sources import their members and print a warning. Merge the containing directory to store the tar file itself. |
| An updated file was skipped | Check the selected mode and exclusions. Use `merge --change-detection=content` for same-size edits with preserved timestamps. |
| A glob matches too little | Top-level patterns match whole paths and `*` does not cross `/`; use a trailing `/` to select a subtree with `rm` or `restore`. |
| `ls -l` fails | Start `cli` for Unix-style listing flags; top-level `ls` has fixed output. |
| `du` and `stats` differ | CLI `du` measures selected logical file versions; `stats` measures all versions and sharing/compression stages. |
| Loading the superblock fails | Try `fsck -nv`, which can inspect a missing or damaged index independently. |
| Empty hash directories remain | `fsck` reports them and can prune them; new deletions prune empty parents automatically. |
| History does not persist | Check warnings, file permissions, and whether stdin/stdout are terminals. |
| `lost+found` recovery is blocked | An archived file or symlink occupies that name; restore it elsewhere if needed, then remove it before retrying. |

If snapshot history exists and the manifest is lost or unreadable, restore
the matching repository backup before repair. Without a trustworthy index,
`fsck` and `rebuild` cannot distinguish historical files from live ones.

Archives use gzip compression and [optional encryption](#encrypt-a-repository).
An index backup alone cannot
restore deleted blocks. Keep a separate copy of the archive when you need an
independent backup; see the [technical manual](technical-manual.md) for storage
and consistency details.
