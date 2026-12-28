# erwtensoep changes

Each dated entry links to a commit on `master`, newest first. Command names and
defaults reflect the code at the time. See the [user manual](docs/user-manual.md)
for current behavior.

## 2026-12-28

- [`21ffaa7`](https://github.com/josvisser66/erwtensoep/commit/21ffaa724769d628250e919a24df2d21c288e10c)
  Both archive formats now support [Azure Blob Storage](docs/user-manual.md#use-azure-blob-storage)
  at `azure://account/container/prefix`. Use an existing container and
  authenticate with Microsoft Entra ID, an account key or a SAS token.
  [`config encrypt`](docs/user-manual.md#config-encrypt) protects literal
  Azure keys and tokens. New data blocks can use the Hot, Cool or Cold tier.
  Writers use [renewable blob leases](docs/user-manual.md#azure-writer-leases),
  conditional index updates and batched journals for automatic merge recovery.
  `recover --list-locks` shows active leases. `merge_repo`, `replicate`
  and `compare` accept Azure on either side, including transfers to and from S3.

## 2026-12-27

- [`fad0729`](https://github.com/josvisser66/erwtensoep/commit/fad07293e62987fbecd281c35c068e96585badd6)
  Added [`recover --list-locks`](docs/user-manual.md#s3-writer-claims) to
  inspect S3 writer claims. On Linux and macOS, `recover` and automatic
  merge recovery can release a claim from the same machine after 60 seconds
  without a heartbeat, provided the original process is gone, the local
  lock is free and the local record confirms all writes have finished.
  Remote and legacy claims still require manual release.
  Fixed conditional index writes on Hetzner Object Storage and clarified
  merge failures when the index cannot be saved. [Rollback and recovery](docs/user-manual.md#interrupted-writes)
  now delete up to 1,000 staged S3 objects per request where supported.
  For unattended backups, [`config encrypt`](docs/user-manual.md#config-encrypt)
  and commands using encrypted S3 credentials accept `--config-password-file`
  or `ERWTENSOEP_CONFIG_PASSWORD`. The file takes precedence.
- [`9eaa67a`](https://github.com/josvisser66/erwtensoep/commit/9eaa67abe7c4780c3ab0a6f8f769718edddfd44d)
  `merge` and `merge_repo` now [recover unfinished destination transactions](docs/user-manual.md#automatic-recovery-during-merges)
  by default. Use `--no-auto-recover` or set `"auto-recover": false` to
  leave recovery to the operator. Dry runs skip recovery. S3 writer claims
  still require explicit release after confirming the writer has stopped.
  Both archive formats now record new S3 object keys in batches before
  uploading or copying data. [`recover`](docs/user-manual.md#recover) reads
  these batches directly, avoiding an archive-wide metadata scan. It also
  handles older journals.

## 2026-12-25

- [`9aae3cf`](https://github.com/josvisser66/erwtensoep/commit/9aae3cfbde4be65be4eb4bd7f022098710271080)
  In [`mc`](docs/user-manual.md#mc), **F2 Info** now shows the same media
  metadata as `file` and lists every other saved version in the open view
  that shares the file's blob. **F5 Restore** copies the latest version of
  a file or directory tree to a host directory. The interactive shell's
  [`restore PATH`](docs/user-manual.md#restore-in-the-shell) also lets you
  choose older versions. Both skip existing files and work with read-only
  archives and snapshots. A [progress indicator](docs/user-manual.md#progress-and-cancellation)
  shows bytes read during large superblock loads, then counts records for
  version 0 or segments for version 1.
- [`1abdf41`](https://github.com/josvisser66/erwtensoep/commit/1abdf41c0bcfa0fdcb6ea315baae48e58ff6a3d0)
  In [`mc`](docs/user-manual.md#mc), **F2 Info** now shows the recursive
  directory size in binary units and exact bytes. It counts the latest
  version of each regular file, including hidden files and each hard-linked
  path, and excludes symbolic links.
- [`294522e`](https://github.com/josvisser66/erwtensoep/commit/294522ece4f77dad0c20bb8fd69febc2dfd51cb0)
  Added [`ln --batch FILE`](docs/user-manual.md#batch-links) to the command
  line and interactive shell. Both index formats create all hard links from
  a JSON array in one transaction. A source can appear more than once, and
  each link can select a different version. A missing source or conflicting
  destination rejects the whole batch. The [Codex plugin](README.md#codex-plugin)
  now uses one `link_files` call for multiple links.
- [`20e40f4`](https://github.com/josvisser66/erwtensoep/commit/20e40f4ec7ab3d18b6f8fe0d0a11d1259686d2cd)
  Added [`ln`](docs/user-manual.md#ln-source-destination) and
  [`file`](docs/user-manual.md#file-path) to the command line and interactive
  shell for both index formats. `ln` gives the latest or a selected file
  version a new path that shares its blob and blocks. The original keeps
  its full history. `file` reads only the first data block and reports
  photo, audio and video metadata as text or JSON. The
  [Codex plugin](README.md#codex-plugin) now prefers archive hard links
  when organizing files and exposes `link_file` through MCP.

## 2026-12-22

- [`5d159fd`](https://github.com/josvisser66/erwtensoep/commit/5d159fd295866a7b4d359a277f11ef7f903695c8)
  Added a [local Codex plugin](README.md#codex-plugin) and the `mcp` command.
  Preview and apply batch moves and renames while preserving every saved
  version. Version 1 archives capture the original layout in a named snapshot
  in the same transaction. The plugin can also create, list, browse, compare
  and delete snapshots.

## 2026-12-21

- [`59e61b2`](https://github.com/josvisser66/erwtensoep/commit/59e61b2e2344ae0bc987d33ed57c0a737eac3089)
  `merge` and `merge_repo` now save errors from all sources in one private
  log under `/tmp` per run. They print the log path on standard error at the
  end, even with `--quiet`. With `--progress=json`, the `error_log` event
  carries the path. Successful runs and warnings alone create no log.
- [`9dc742b`](https://github.com/josvisser66/erwtensoep/commit/9dc742b6e4c12ccdefb5a8d8ff17e796f33fa486)
  Added tombstones to the command line, `cli` and `mc`. Placing a tombstone
  removes every version of a path and its descendants from the live archive
  and all named snapshots. Future merges skip those paths. Added commands
  to list and remove tombstones and export them as rules in `.erwtensoep`.

## 2026-12-20

- [`80b909a`](https://github.com/josvisser66/erwtensoep/commit/80b909a0b24dd3eaa4afd624655c730d7b24c282)
  Documented all commands in the README and user manual and added a
  changelog with a summary and link for each commit.
- [`6894cb0`](https://github.com/josvisser66/erwtensoep/commit/6894cb0dc9764252340fe4e13f4436f0b8e5b4ee)
  Added `init`, password rotation with `passwd`, and index recovery from backups.
  New maintenance commands include `prune`, `gc`, `heal` and `replicate`. Users can
  inspect `history`, compare trees with `diff`, export tar files, mount read-only
  views and open `zip://` and `tgz://` repositories. The same change tightened
  restore and configuration checks, made index updates incremental and added
  regression tests and CI for Linux and macOS.

## 2026-12-19

- [`686fe6f`](https://github.com/josvisser66/erwtensoep/commit/686fe6fbd9f837b27eadff945c465de113ef976f)
  Added password-based authenticated encryption for repository data and metadata.
  Named snapshots now preserve a version 1 generation without copying blocks, and
  deletion, repair and recovery protect data that snapshots still reference.
- [`3a71ec7`](https://github.com/josvisser66/erwtensoep/commit/3a71ec734e743023c7237f00d56f0867274ca18a)
  Introduced version 1 archives with SHA-256 object IDs and a segmented index that
  supports targeted lookups. Added `migrate` to convert a version 0 archive into a
  separate destination while preserving saved versions and shared data.
- [`0b897c2`](https://github.com/josvisser66/erwtensoep/commit/0b897c2521467ad654ae28ad89f1dc2bcbb5a4da)
  Reduced memory use by writing index records incrementally, building directory
  listings on demand and sorting large comparison inventories on disk. Added
  benchmarks for archive operations and browsing.
- [`7182ec0`](https://github.com/josvisser66/erwtensoep/commit/7182ec0c9e76063ec82d0c461242637658860af7)
  Added `--workers` for bounded parallel block processing in `merge`, `merge_repo`
  and `verify`. Reduced S3 requests by checking object existence without downloading
  data and collecting stored sizes from paginated listings.
- [`bb8862f`](https://github.com/josvisser66/erwtensoep/commit/bb8862f4a459874639b4a0a88e3537b36d0fb010)
  Added quiet and JSON progress modes, showed edit progress in `mc`, and propagated
  cancellation through archive operations and S3 requests. Interrupted writes
  preserve completed checkpoints and allow cleanup.
- [`0078c8c`](https://github.com/josvisser66/erwtensoep/commit/0078c8cb16a84491fe688cb2105475b26ec1cbc4)
  Coordinated writes with repository locks, transaction journals, index backups and
  conditional S3 updates. Added `recover` to undo staged additions or finish pending
  deletions after an interruption.
- [`4ca19db`](https://github.com/josvisser66/erwtensoep/commit/4ca19dbecb7f7a0b3c7184738d03d149c240500b)
  Replaced loosely typed entry versions with file and symlink records. Shared
  metadata and reference checks across normal reads, repository merges, `fsck` and
  `rebuild`, while allowing recovery tools to use intact records.
- [`a1c55ae`](https://github.com/josvisser66/erwtensoep/commit/a1c55aea9279666d475f4203a47f13ae0041f781)
  Made restore verify temporary files before atomically replacing destinations and
  added `--overwrite` policies. Made content checks the merge default to catch edits
  with unchanged timestamps. Added distinct exit codes for partial backups,
  integrity findings and interruptions.
- [`b418a32`](https://github.com/josvisser66/erwtensoep/commit/b418a32b547f867f91ac6692501a23ff2a3970a0)
  Added per-version progress to `merge_repo` and scan progress to tar imports. Added
  `merge --single_pass` to stage data while reading tar or gzip tar once and publish
  the index after validation. Two-pass import remained the default.
- [`294b7c6`](https://github.com/josvisser66/erwtensoep/commit/294b7c6affcf963e1ca7b3b8d39a2a2a95303b8a)
  Added `merge_repo --dry-run` to count new entries, blobs and blocks, estimate
  bytes transferred through the client, and predict hard links, server-side copies
  and direct copies.
- [`9585568`](https://github.com/josvisser66/erwtensoep/commit/9585568297b183a8cf40cf14f07fcb1b7a677936)
  Added `merge_repo SOURCE` to merge saved versions into the repository selected by
  `-a`. It reuses existing blocks, prefers local hard links or S3 server-side
  copies, and accepts `--copy_blocks` for independent local copies.

## 2026-12-18

- [`305dc4c`](https://github.com/josvisser66/erwtensoep/commit/305dc4c4287d8f9aeeb125443d84bcc02dcc61ed)
  Added `config encrypt` to protect literal S3 credentials while leaving `$NAME`
  references intact. Commands prompt for a password only when they need an encrypted
  value and fail if no terminal is available.
- [`7dced2d`](https://github.com/josvisser66/erwtensoep/commit/7dced2d3add2f4687a4a0a953538e16d71f379fa)
  Added `config` to validate configuration and display effective settings with
  secrets redacted, without opening a repository. Added `config --check` for
  validation alone.
- [`1a46fa3`](https://github.com/josvisser66/erwtensoep/commit/1a46fa373e7596b9710e22b05edd9baaacfea060)
  Added `@name` repository aliases with optional read-only protection. S3 buckets
  can now have their own server, signing region and credentials, with support for
  literal values and environment variable references.
- [`1e0db73`](https://github.com/josvisser66/erwtensoep/commit/1e0db73616c8b03787d733fd93ed0485f27f0377)
  Unified repository addresses across commands with `file://`, `tar://`, `s3://` and
  `memory://` URLs. Kept bare directory paths and the shorthand for existing tar
  files.
- [`3003b1b`](https://github.com/josvisser66/erwtensoep/commit/3003b1be5f0843678171409b728ebaf8fbf3cd33)
  Added `mc`, a two-panel terminal file manager for browsing an archive, inspecting
  entries, viewing text, moving or renaming paths and deleting saved versions.
  Read-only repositories disable edits.

## 2026-12-14

- [`b278eb3`](https://github.com/josvisser66/erwtensoep/commit/b278eb31a24b5db1258eaac3e8b926f60a190a86)
  Added `make test-filegen` and reproducible file histories for directory and gzip
  tar imports against local storage and a test S3 server. The suite checks dry runs,
  repeat merges, integrity and restoration of every saved version.
- [`a47f939`](https://github.com/josvisser66/erwtensoep/commit/a47f939c8b3dd8c91c53107d1a7a4541a8ccb97e)
  Added read-only browsing and restore from uncompressed tar repositories, along
  with `--read-only` protection for writable backends. Added `compare` to find
  missing or different physical objects on either side of a comparison.

## 2026-12-07

- [`bee78f1`](https://github.com/josvisser66/erwtensoep/commit/bee78f1c2a0f82ecd3ff84992c8c4c9f96d1c534)
  Changed the running byte count during `merge` to human-readable units such as KB,
  MB and GB.

## 2026-10-20

- [`7967e48`](https://github.com/josvisser66/erwtensoep/commit/7967e4899ffe5ad165cf31332021df995f21acaa)
  Aligned top-level `rm` with restore and shell selection rules. When a file and
  directory share a name, `rm a` selects the file and `rm a/` selects its
  descendants.
- [`49a965f`](https://github.com/josvisser66/erwtensoep/commit/49a965f745d4d9fcab0e28587f7de2b293ae839e)
  Distinguished a file named `a` from the directory `a/` in shell listings,
  completion and restore. Restore now rejects conflicting selections before writing
  output.

## 2026-10-19

- [`92b4c61`](https://github.com/josvisser66/erwtensoep/commit/92b4c61c74c50dcfcf8f2d5e7e7e55422a8031ed)
  Allowed `merge` to import members of `.tar`, `.tar.gz` and `.tgz` files alongside
  source directories. Added support for tar links, exclusion rules and size filters.

## 2026-10-18

- [`3382f0a`](https://github.com/josvisser66/erwtensoep/commit/3382f0a2cf615e0a8d3d94bd7e5999f525a23823)
  Added numbered version selection to listing, reading, restore and removal
  commands. Added `versions` in the shell and options to select the latest version
  or remove all versions without choosing individually.
- [`71e76f9`](https://github.com/josvisser66/erwtensoep/commit/71e76f97d5ce283c8d2b246c7e5601ee998de22a)
  Added the Apache License 2.0 and introduced erwtensoep as a backup tool in the
  README.
- [`1604e26`](https://github.com/josvisser66/erwtensoep/commit/1604e2674b3561e10a0cff1e6a7cfd306182bb86)
  Removed the temporary `resume` script used to reopen a Codex session.
- [`93b4eb3`](https://github.com/josvisser66/erwtensoep/commit/93b4eb39d04fb884d084bfccc034a24aa3cb1308)
  Added S3-compatible storage under `s3://bucket/prefix`, with configurable
  endpoints, signing regions and environment credentials. Documented setup and
  tested the backend against a local S3 server.
- [`541f028`](https://github.com/josvisser66/erwtensoep/commit/541f028c375640ce7329d243892b729e32edafd8)
  Added `fsck` inspection and repair, including `lost+found` recovery. Added shell
  removal that preserves shared data and cleans up empty storage directories.
  Introduced the user and technical manuals.

## 2026-10-17

- [`b6f7dac`](https://github.com/josvisser66/erwtensoep/commit/b6f7dac54ddf5b1932ca05b20bcc3d80ccdff7e7)
  Separated savings from file sharing, block sharing and compression in `stats`.
  Saved a bounded shell history across sessions and added trailing slashes to
  directory prompts.
- [`236aa29`](https://github.com/josvisser66/erwtensoep/commit/236aa29225692261362de6cf999cba035975979f)
  Added a `resume` shortcut for reopening the project’s Codex session.
- [`004c60d`](https://github.com/josvisser66/erwtensoep/commit/004c60de91ef3a743ae32e8437e6193c641ce00d)
  Added the interactive `cli` shell with directory navigation, tab completion,
  command history, text viewing and disk usage reports. It reads archived files
  without extracting them.
- [`e0b3136`](https://github.com/josvisser66/erwtensoep/commit/e0b313651699f6567e1a39718e5c1e66a87d419a)
  Added a streaming reader for saved file versions that opens and decompresses one
  block at a time.

## 2026-01-25

- [`6e7d79d`](https://github.com/josvisser66/erwtensoep/commit/6e7d79dc4c6f23bd0c1bdb962276bff777e4ba23)
  Added `restore`, `rm` and `verify`, simplified archive listings to `ls`, and
  introduced command defaults in `~/.erwtensoep.json`. Separated local and in-memory
  storage behind a common interface and added unit and CLI integration tests.

## 2025-01-10

- [`b80e567`](https://github.com/josvisser66/erwtensoep/commit/b80e5674523e265dd63b65a45abd688b2155a7ad)
  Removed stored blob reference counts and the bookkeeping that updated them during
  merge and rebuild. Added per-file transfer rates to merge output.

## 2025-01-05

- [`81361a5`](https://github.com/josvisser66/erwtensoep/commit/81361a5f1f71a925ff9ec3f353ad288f5a3f43d7)
  Added the `recipe` command to print a recipe for Dutch split pea soup.

## 2025-01-01

- [`fb80264`](https://github.com/josvisser66/erwtensoep/commit/fb802645509c5a183003880d39134cb0fe1f83e4)
  Added elapsed-time reporting for reading the superblock.
- [`86f9c74`](https://github.com/josvisser66/erwtensoep/commit/86f9c741b1a1555ceb5b8f32ceffd370e5b756cb)
  Implemented `list versions` to display metadata for every saved version of each
  matching path. Shared regular-expression filtering with `list entries`.
- [`6f14853`](https://github.com/josvisser66/erwtensoep/commit/6f148533faf7db2beec2c8c7b0813b2d9f7b6db8)
  Added `list entries` with regular-expression filters and a long listing that shows
  the version count and latest metadata. Registered a placeholder for
  `list versions`.
- [`e775226`](https://github.com/josvisser66/erwtensoep/commit/e775226f8b7b7a342f0a6b16be77bad10b8b41e3)
  Fixed incomplete compressed indexes by closing the gzip writer before the output
  file. Added timings for superblock writes and file processing.
- [`a6252f7`](https://github.com/josvisser66/erwtensoep/commit/a6252f76f53d1d646af22e3875b4f5fea66b6a74)
  Switched the archive index to gzip-compressed JSON in `superblock.json.gz` and
  updated the reader to decompress it.
- [`ce600b4`](https://github.com/josvisser66/erwtensoep/commit/ce600b4ddd1741164437305456aa253c19a99c6d)
  Made merge checkpoints honor the configured `--sb-write-threshold` value.
- [`91802e2`](https://github.com/josvisser66/erwtensoep/commit/91802e2689f6b2846f2e5aeb576926c244ed3217)
  Added `stats` to report paths, saved versions, blobs, blocks and byte totals.
  Renamed the archive location flag to `--archive-dir` and kept `-a`.
- [`4e26fd9`](https://github.com/josvisser66/erwtensoep/commit/4e26fd916b99841cd56c068f55dd9453cecc59fc)
  Consolidated archive settings in a shared options structure and introduced the
  `--sb-write-threshold` flag for configuring checkpoint frequency.

## 2024-12-31

- [`b91a1fa`](https://github.com/josvisser66/erwtensoep/commit/b91a1fa476651b7a471fe6aadb5818982b5994e7)
  Made `merge` respond to `SIGINT` and `SIGTERM` during directory traversal and file
  reads. Displayed the running byte count for each file.
- [`ccbf98c`](https://github.com/josvisser66/erwtensoep/commit/ccbf98cf53e9e569efb7ae733755abe2baea148f)
  Added file sizes, symlink targets and elapsed times to merge and rebuild output.
  Reconstructed cached blob sizes and block-to-blob references when loading the
  index.

## 2024-12-30

- [`98b0821`](https://github.com/josvisser66/erwtensoep/commit/98b08219724431e026b158213d9f9e2adf61c0e8)
  Formatted the total bytes written by a merge in human-readable units.
- [`4ce1afa`](https://github.com/josvisser66/erwtensoep/commit/4ce1afa5145e38f2bcf9d549950b0df60f6b1331)
  Merged the new four-character storage path layout with the changes for dry runs
  and file size filters.
- [`3fec654`](https://github.com/josvisser66/erwtensoep/commit/3fec6549cc3b1646641bde6c0015d6223df096bf)
  Added `merge --dry-run` to preview writes and report estimated bytes. Replaced
  `--size-limit` with separate `--min-size` and `--max-size` filters.
- [`622e948`](https://github.com/josvisser66/erwtensoep/commit/622e9484be7d7b630ef10fe4a5a178677666e8e0)
  Shortened storage paths by splitting each 16-character object ID into
  four-character groups, producing three directory levels and a filename.

## 2024-12-29

- [`39e8967`](https://github.com/josvisser66/erwtensoep/commit/39e8967a4b8d038df4ff9c69a0a76a7e0a401f01)
  Allowed directory scans to continue past permission errors when reading
  directories or their `.erwtensoep` exclusion files.
- [`8d6f0a0`](https://github.com/josvisser66/erwtensoep/commit/8d6f0a02a30cbe0f88431fd8a34e0be715aceca2)
  Centralized block records in the superblock and stored ordered block IDs in each
  blob. Recorded uncompressed object sizes in gzip headers so rebuild could recover
  block sizes.
- [`df42f37`](https://github.com/josvisser66/erwtensoep/commit/df42f37b64ab52fbf04aeaa0ed78264d6b957472)
  Implemented `rebuild` to reconstruct a separate `rebuilt_superblock.json` from
  stored blob and entry records. Updated merges to save symlink descriptors and
  added the `hello` command.
- [`51b53e7`](https://github.com/josvisser66/erwtensoep/commit/51b53e7b7c5669d9e21e57e5778daccc5c48dfcd)
  Added placeholder source files for `hello`, `rebuild` and the filesystem code for
  reconstructing an index.
- [`d68d986`](https://github.com/josvisser66/erwtensoep/commit/d68d9863fcc7f6c5fc504e9aa6462fe866ca2653)
  Made `merge` check the write threshold after each successful regular-file import
  so long backups could save the superblock between files.
- [`cca89bf`](https://github.com/josvisser66/erwtensoep/commit/cca89bfe8a643fd8b8e5ed81db7b3cdbd94bd90e)
  Raised the superblock checkpoint threshold from 1 KiB to 10 MiB.
- [`d492672`](https://github.com/josvisser66/erwtensoep/commit/d492672cd5bb4534b413a09f00913c4179dbd455)
  Added `merge --size-limit` to skip regular files larger than a specified number of
  bytes.

## 2024-12-28

- [`e9743a9`](https://github.com/josvisser66/erwtensoep/commit/e9743a972e2c5d76afab7dacfdcb3a13f4b63d5a)
  Stored blob and regular-file entry descriptors alongside data blocks so metadata
  could be recovered independently of the superblock. Added per-source and overall
  merge totals.
- [`8b85aa6`](https://github.com/josvisser66/erwtensoep/commit/8b85aa6b88c75d11508103bd79528a2445e2627a)
  Introduced the `merge` subcommand for one or more source directories, gzip
  compression for stored data and inherited exclusion patterns in `.erwtensoep`
  files.

## 2024-12-27

- [`17d049c`](https://github.com/josvisser66/erwtensoep/commit/17d049ccef24fc1c55f48fd27d988d5f02791391)
  Created the first directory backup tool. It recorded regular files and symlinks in
  a JSON superblock and stored file contents in 1 MiB blocks identified by CRC64
  checksums.
