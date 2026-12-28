# erwtensoep technical manual

[README](../README.md) · [User manual](user-manual.md)

This document describes the current repository and archive format. Source links
are relative to this manual so they work in a checkout and on repository hosts.
For command syntax and everyday workflows, use the user manual.

## Contents

- [Repository map](#repository-map)
- [Program initialization](#program-initialization)
- [Archive model and format](#archive-model-and-format)
- [Storage abstraction](#storage-abstraction)
- [Structured progress and cancellation](#structured-progress-and-cancellation)
- [Repository transactions and recovery](#repository-transactions-and-recovery)
- [Merge pipeline](#merge-pipeline)
- [Reading, browsing, and restoring](#reading-browsing-and-restoring)
- [Linking a file version](#linking-a-file-version)
- [Removal and reference tracking](#removal-and-reference-tracking)
- [Statistics](#statistics)
- [Verification, fsck, and rebuild](#verification-fsck-and-rebuild)
- [Consistency and implementation limits](#consistency-and-implementation-limits)
- [Development and testing](#development-and-testing)

## Repository map

The Go module is `josvisser.nl/erwtensoep`. It builds one executable from `cmd`;
there is no server process or external database.

```text
erwtensoep/
├── cmd/                 Executable, command handlers, interactive shell, tests
├── internal/
│   ├── archiveformat/   Index decoding and archive record checks
│   ├── fs/              Archive model, operations, validation, tests
│   ├── storage/         Object-storage interface and backends, tests
│   ├── testutil/azuretest/ Isolated Azurite process for Azure integration tests
│   ├── testutil/s3test/  Local S3 HTTP fixture shared by tests
│   └── progress/        Synchronous operation events and timing
├── docs/                User and technical manuals
├── bin/                 Local build output; ignored by Git
├── erwtensoep.json      Example configuration with named repositories
├── erwtensoep-s3.json   Two S3 providers with per-bucket connection settings
├── go.mod, go.sum       Module definition and dependency checksums
├── Makefile             Build, test, and vet targets
├── README.md            Project entry point and feature overview
└── LICENSE              Apache License 2.0
```

| Source area | Responsibilities |
| --- | --- |
| [`cmd/main.go`](../cmd/main.go), [`config.go`](../cmd/config.go), [`flags.go`](../cmd/flags.go) | Root Cobra command, home configuration, shared options, backend selection, exit status. |
| [`cmd/config_command.go`](../cmd/config_command.go), [`config_validate.go`](../cmd/config_validate.go) | Effective configuration, strict validation and credential redaction. |
| [`cmd/config_encrypt.go`](../cmd/config_encrypt.go), [`config_crypto.go`](../cmd/config_crypto.go) | In-place configuration encryption, password selection and deferred credential decryption. |
| `cmd/merge.go`, `list.go`, `remove.go`, `restore.go`, `verify.go`, `rebuild.go`, `stats.go`, `fsck.go` | Top-level command arguments, output, and confirmation behavior. |
| [`cmd/cli.go`](../cmd/cli.go), [`cli_fs.go`](../cmd/cli_fs.go) | Shell loop, tokenizer/globbing, on-demand directory listings, archive path resolution. |
| `cmd/cli_commands.go`, `cli_versions.go`, `cli_display.go`, `cli_rm.go`, `version_selection.go`, `remove_versions.go` | Navigation/listing/usage, saved-version tables, streaming display/pager, and shared single/multiple version-selection prompts. |
| [`cmd/cli_input.go`](../cmd/cli_input.go), [`cli_history.go`](../cmd/cli_history.go) | Terminal editor, completion, persistent history. |
| [`internal/fs/superblock.go`](../internal/fs/superblock.go), `options.go`, `storage.go` | Index lifecycle, serialization, options, default backend. |
| `internal/fs/block.go`, `blob.go`, `regularfile.go`, `symlink.go`, `filestats.go` | Object types, IDs, source metadata, file ingestion. |
| `internal/fs/merge.go`, `read.go`, `restore.go`, `remove.go`, `stats.go` | Archive operations. |
| [`cmd/ln.go`](../cmd/ln.go), [`internal/fs/link.go`](../internal/fs/link.go) | Version selection and creation of a second path for existing file data. |
| [`cmd/file.go`](../cmd/file.go), [`internal/media`](../internal/media) | Read-only inspection of the first data block and text or JSON media reports. |
| `internal/fs/merge_tar.go`, `merge_tar_single.go` | Tar/gzip validation, exclusion discovery, metadata conversion, hard-link resolution and both import modes. |
| `internal/fs/merge_stage.go` | Object reuse and rollback for single-pass tar imports and repository merges. |
| `cmd/merge_repo.go`, `internal/fs/merge_repo.go`, `internal/storage/transfer.go` | Repository version union, block reuse, hard links, server-side copies and fallback transfers. |
| [`internal/archiveformat`](../internal/archiveformat), [`internal/fs/metadata.go`](../internal/fs/metadata.go), [`objects.go`](../internal/fs/objects.go) | Shared index decoding, record validation, reference checks and compressed object readers. |
| [`internal/fs/fsck.go`](../internal/fs/fsck.go) | Inspection, repair planning and repair execution. |
| [`cmd/snapshot.go`](../cmd/snapshot.go), [`internal/fs/snapshot.go`](../internal/fs/snapshot.go) | Snapshot catalog, historical views and object retention. |
| [`cmd/tombstone.go`](../cmd/tombstone.go), [`internal/fs/tombstone.go`](../internal/fs/tombstone.go), [`internal/fs/ignore_export.go`](../internal/fs/ignore_export.go) | Repository exclusions, historical removal and export to source rules. |
| [`cmd/repository_password.go`](../cmd/repository_password.go), [`internal/storage/encryption.go`](../internal/storage/encryption.go) | Repository password input, authenticated object encryption and transaction support. |
| `internal/fs/verify.go`, `rebuild.go` | Object verification and separate index reconstruction. |
| [`index.go`](../internal/fs/index.go), [`segments.go`](../internal/fs/segments.go) | Index query interface and version 1 segment storage. |
| [`migrate.go`](../internal/fs/migrate.go), [`identity.go`](../internal/fs/identity.go) | Version conversion and object identity. |
| `cmd/compare.go`, `internal/fs/compare.go`, `internal/storage/walk.go` | Read-only physical comparison of local, tar/gzip, ZIP, S3 and Azure repositories, independent of the superblock. |
| [`internal/storage/backend.go`](../internal/storage/backend.go), [`location.go`](../internal/storage/location.go), `local.go`, [`s3.go`](../internal/storage/s3.go), [`azure.go`](../internal/storage/azure.go), `memory.go`, `path.go`, `inventory.go` | Object operations, shared fan-out mapping, memory backend, key validation, inventory/pruning. |
| `internal/storage/tar.go`, `readonly.go`, `internal/tarutil/paths.go` | Direct read-only tar access, backend write protection, and shared tar path/framing rules. |

Direct dependencies declared in [go.mod](../go.mod) are Cobra and pflag for
commands/options, `go-humanize` for formatted sizes, and `golang.org/x/term` for
terminal editing and paging. Azure SDK for Go supplies `azblob`, `azcore` and
`azidentity` for Blob Storage, conditional operations and authentication.
AWS SDK for Go v2 supplies the S3 client, endpoint
resolution, signing, and retries; Smithy supplies API/HTTP error types. `x/crypto` provides Argon2id
and XChaCha20-Poly1305, and `x/sys` supplies Unix system calls. `mousetrap`
and SDK support modules are indirect dependencies. Gzip, JSON,
hashing, filesystem access, and concurrency primitives come from the Go standard
library. The module declares Go 1.23.2; the selected SDK versions preserve that
requirement. Exact dependency versions are recorded in the module files.

## Program initialization

Package `main` registers commands through `init` functions. Cobra's root
`PersistentPreRunE` performs these steps before ordinary command execution:

1. Load `~/.erwtensoep.json` and apply top-level settings, then the selected
   command section. Flags explicitly set by the user retain precedence.
2. Expand an `@name` using the top-level `repositories` map, then pass the
   resulting URL or bare path to `storage.ParseRepositoryLocation`.
   The schemes `file`, `tar`, `tgz`, `zip`, `s3`, and `memory` select the corresponding
   backend. Bare paths default to directories. Existing regular files with a
   tar suffix keep their tar shorthand. Local and tar paths become absolute,
   and URL paths are percent-decoded once. The old `local` selector accepts
   all URL schemes like `auto`. The other selectors must agree with a URL.
3. Check the effective read-only setting and the resolved packed backend before
   opening storage. Reject write commands and force check-only mode for fsck.
   Only a local directory backend can prompt to create a missing directory.
   Read-only mode, fsck and recovery require an existing repository. `hello` and
   `recipe` skip repository initialization.
4. Open the selected backend with `RepositoryLocation.Open`. S3 resolves the
   bucket's server, signing region and credential source before constructing
   the client. Azure resolves the account and creates its client lazily.
   Encrypted credentials are unlocked on the first request that needs them.
   Memory creates a fresh store for this invocation.

The CLI resolves names only in repository positions. `repositoryAliases.resolve`
does a single case-sensitive lookup after the command selects its location.
Unknown names, empty targets and nested aliases fail before opening storage.
A named repository can add read-only protection to the applicable command
defaults. An explicit `--read-only=false` overrides configured protection
for writable backends. Filesystem and storage packages receive the resolved
address and have no dependency on the user's configuration file.

`compare` has its own initialization hook. It applies configuration, selects
the left operand from arguments or `archive-dir`, and resolves both names
before opening read-only physical walkers. It never creates storage or loads
a superblock. Both locations are validated before scanning starts.

`merge_repo` resolves both repository names using one configuration load.
The normal destination checks reject read-only access before opening the
source. The source backend is selected independently from its URL or path.
Both repositories share S3 bucket settings, Azure account settings and the configuration unlock.

Configuration uses pointer fields to distinguish an omitted value from zero or
false. `applyConfigSection` sets the value of each applicable flag unless it
was explicitly supplied on the command line. It leaves the flag's changed
marker intact so command settings can override shared defaults. Fsck's repair
and verbosity flags are local command variables, not configuration fields.
S3 settings include the shared `endpoint_url` and `region` defaults and a
configuration-only `s3-buckets` map. Each section loads the legacy
`s3-credentials` map first, then overlays the individual `server`, `region`
and `credentials` fields from `s3-buckets` by exact bucket name. A command
section inherits omitted fields and replaces a supplied credential pair
as a unit. Global flag normalization aliases `--endpoint_url` to
`--endpoint-url`. The explicit flag markers in `storage.S3Options` keep
command-line overrides distinct from shared defaults, even for empty values.

`config` bypasses normal startup. It reads the same file, decodes it with
unknown-field checking and scans JSON tokens for duplicate keys and nulls.
Ordinary execution uses the same strict decoder and checks supported options
in the active section. Both paths share command section
selection, scalar fields, alias resolution, Azure account merging, S3 bucket merging and region
selection. Inspection validates every section and explicit credential
reference before writing output. It builds a separate report with redacted
credential fields and never serializes the original credential structures.
It can stat a bare path to recognize a tar, but never opens a backend.

`config encrypt` uses the strict JSON decoder and token offsets to replace
only literal S3 and Azure credential strings in shared and command-specific settings.
It skips environment references. When adding a key to an encrypted file,
it authenticates the existing fields before encrypting the new values.
With no new literals it skips password entry and disk writes. It writes
the protected output to a mode-`0600` temporary file beside the resolved
target, syncs it, checks for concurrent edits and renames it over the target.

Each `ENC[v1:…]` string contains unpadded standard Base64 encoding of the
16-byte file salt, a fresh 12-byte nonce and AES-256-GCM ciphertext with
a 16-byte tag. The 32-byte key is derived using Argon2id with three passes,
64 MiB and four lanes, the second profile in
[RFC 9106 §4](https://www.rfc-editor.org/rfc/rfc9106.html#section-4).
The authenticated data binds the value to the application, version, command
section, configuration layout, exact bucket name and field. Inspection checks
the envelope format without decrypting it. Other settings remain editable.

Archive methods receive [`fs.Options`](../internal/fs/options.go). Most commands
load the index with `GetSuperblock`. Fsck and rebuild take independent paths to
avoid requiring a healthy loaded index. All three use `ensureStorage`, which
uses the same resolver and backend constructors for direct filesystem-package
callers. It keeps the configured address intact, opens filesystem repositories by
absolute path, and reuses an injected backend. Merge uses the resolved local
directory to exclude the repository from its own input tree. `main` exits with status 1 when Cobra
returns an error. Individual merge failures can be accumulated as reported
counts, and the interactive shell catches command errors and keeps running;
neither necessarily produces a failing process exit.

## Archive model and format

### Repository opening and views

The command policy in `cmd/repository.go` separates write access, snapshot
support and opening intent. `OpenExisting` rejects a missing superblock.
`OpenOrCreate` is for imports. `CreateNew` checks for an empty destination.
`OpenForRecovery` permits explicit candidate inspection with a damaged
or missing root. `init` writes an empty generation under the writer lock.
The storage layer also enforces read-only access. A selected snapshot
is immutable, including access through interactive commands.

### Entries, blobs, and blocks

```mermaid
flowchart LR
    S[Superblock] --> E[Path → entry versions]
    S --> B[Blob index]
    S --> K[Block index]
    E --> R[Regular-file entry]
    E --> L[Symlink entry: target text]
    R --> B
    B --> O[Ordered block IDs]
    O --> K
    K --> D[Gzip-compressed data objects]
```

An **entry** describes a version of a path. A regular-file entry references a
**blob**, which describes complete file content as an ordered sequence of
**blocks**. Multiple entries can reference one blob. Different blobs can
reference the same block, and one blob can repeat a block ID.

Symlink entries contain target text and metadata; they do not reference blobs.
Directories have no stored entries. The CLI synthesizes directories from path
prefixes, which is why empty source directories cannot be reconstructed.

`Entry` is an internal interface implemented by `RegularFile` and `Symlink`.
It exposes metadata and path accessors plus private marker and hash methods.
Each path maps to a `Versions` collection keyed by entry ID. Its values are
typed as `Entry`. Browsing and restoration both use `Versions.Latest`, which
orders versions by timestamp, then the index-only `Current` preference,
then revision, then entry ID.

### Superblock

The root object is `superblock.json.gz` in both formats. The following
fields describe the default version 0 index.

| JSON field | Representation |
| --- | --- |
| `version` | Format version `0`. |
| `generation` | Index generation, incremented by `Write` before serialization. |
| `last_update` | Time serialized by Go's JSON time encoder. |
| `entries` | Map from relative path to a map of entry ID → entry record. |
| `blobs` | Map of blob ID → blob descriptor. |
| `blocks` | Map of block ID → `{ "id": "...", "size": N }`. |

The superblock contains enough metadata to navigate entries and locate data
blocks without reading every descriptor. Separately stored blob and entry
records allow reconstruction when the index is missing or damaged.

`GetSuperblock` and both sides of `merge_repo` use the same strict loader.
A writable repository without an index starts with an empty in-memory index.
A legacy `superblock.json` can only be opened read-only. The loader prefers
`superblock.json.gz` and falls back to plain JSON only if the gzip file is absent.
A read-only repository needs an index to open.

`archiveformat.DecodeIndex` checks the header and sections, requires a single
JSON document, and reads through the gzip checksum. It retains individual
records as raw JSON so `fsck` can recover good records independently. Ordinary
commands stop on any reported index problem. An unsupported format version
or duplicate top-level field prevents even automatic repair.

The loader checks block IDs and lengths, ordered blob hashes, entry types,
paths, version IDs, references and size totals. It populates parsed sizes and
reference counts as it builds the typed index. It releases decoded raw
records and reuses validated IDs and path strings. Opening an index
requires no separate descriptor or block payload reads. Use `fsck` to compare
the index with stored objects.

### Version 1 manifest and queries

The gzip-compressed JSON manifest keeps `version`, `generation` and
`last_update`. A `segments` object replaces the three inline maps. Each
nonempty slot maps to the lowercase SHA-256 digest of the **compressed**
bytes of `index/<digest>`. A slot is the section name, a slash, and the
first hexadecimal digit of SHA-256 of the record key. The key is the path
for `entries` and the object ID for `blocks` and `blobs`. This gives each
section 16 stable partitions. All versions of a path share one partition.
A segment contains a gzip-compressed JSON object using the same record
schemas and sorted keys as the inline index. An empty repository has
`"segments":{}`. Invalid slots, duplicate slots and mixed layouts are errors.

[`fs.Index`](../internal/fs/index.go) provides `Lookup`, `List`, `GetBlob`,
`GetBlock` and `ReadFirstBlock`. The version 0 implementation uses validated in-memory maps.
The version 1 implementation opens the manifest and, when present, the
snapshot catalog. `Snapshots` lists that catalog. An exact lookup
fetches at most one segment. A trailing-slash prefix can use an optional `directories` map in the live
manifest. Each value is a 16-bit mask of the entry partitions containing
descendants. The writer omits the map above 16,384 directories. Readers
scan all entry partitions when hints are absent, including historical
manifests. A scoped LRU holds compressed segment bytes. The default budget
is 32 MiB and `--index-cache-bytes -1` disables caching. Each verification
starts with a fresh view. Snapshot traversal skips duplicate segment maps. The `ls` and `file` commands use this interface.
Point queries validate the requested records and the containing segment.
Writers, interactive browsers, restore and full checks still materialize
the complete typed index and validate cross-references. Ordinary version 1
reads decode one raw partition at a time in block, blob, then entry order.
Repair keeps the raw records available for diagnosis.

Append and removal transactions identify changed partitions and reuse the
other manifest references. Unknown edit types fall back to recomputing all
partitions. On publication, the writer serializes one changed segment at a
time and compares each digest with the active manifest. It reuses unchanged
segments without another storage request. A changed segment is uploaded
only if its contents are absent. Writes use the existing journal, lock
and conditional root publication. A failed publication rolls back staged
objects. Recovery refuses to delete any segment in the active manifest.
`fsck` can reconstruct missing or corrupt segments from stored descriptors.
If no snapshot catalog exists, a missing root's version can be inferred
from the object ID widths. Mixed
formats prevent repair. Old segments stay available to backup manifests.
Run `gc` explicitly to collect unreachable segments.

### Named snapshots

Version 1 reserves the manifest slot `snapshots/0`. Its digest identifies a
gzip-compressed JSON map at `index/snapshots/<digest>`. Every value records
the captured `generation`, `last_update`, creation time (`created`), and
the immutable data `segments` map, excluding the catalog itself. Readers
validate names, reject nested catalogs and verify segment digests. Version 1
binaries predating snapshots reject the unknown slot.

Creation and deletion use the normal writer lock, generation check, journal
and atomic root publication. They reuse the data segment IDs. Selecting a
snapshot substitutes its saved manifest and wraps the backend read-only.
A live removal or move filters its planned deletions against every saved
graph before publication. Deleting a snapshot starts with its referenced
objects and subtracts live references and those of the remaining snapshots.
Recovery also checks historical references before removing objects. Scanning
multiple snapshots for cleanup loads one historical index at a time.

Live `verify` checks the union of all reachable objects. A selected view
restricts the inventory to that generation. `fsck` checks snapshot-only
objects independently and excludes them from live reconstruction and
orphan recovery. Damaged historical data can block repair. If a root is
missing or malformed, the separate catalog directory signals that a blind
rebuild could resurrect historical entries. Even a superseded catalog
causes a conservative refusal until a valid manifest is restored. Old
segments and catalogs are retained, but only current snapshot references
protect file data against reclamation.

### Tombstones

Both the version 0 index and version 1 root manifest can contain a
`tombstones` array of sorted, unique, validated relative paths. Empty sets
are omitted. The set belongs to the repository and applies across all views.
Readers predating this field can drop it on write. A missing root cannot be
used to infer exclusions from stored objects.

Placing a marker filters the live graph and each historical graph. Changed
snapshots retain their creation metadata and point to replacement immutable
segments. The writer stages these segments in the same transaction as the
new catalog, remaining live entries and marker list. Entries are counted once
by ID across views. The writer subtracts live and surviving snapshot references
from retirement candidates before deleting objects after publication. Marker
removal changes only the exclusion policy. Old metadata can survive in index
backups and obsolete segments.

Directory imports skip a matching child before descending. Tar selection and
repository merges check the path and its slash-delimited ancestors.
Single-pass imports can temporarily stage an excluded payload because an
included hard link can still reference it. Replication filters the donor's
live and historical views before copying the referenced objects. Migration
and initial replication carry the source policy into a new repository.

The [shell](../cmd/cli_tombstone.go) resolves all operands before calling
`ChangeTombstones` once. The [file manager](../cmd/mc_edit.go) passes the
selected row's literal path to the same operation. `PreviewTombstones` runs
the removal plan with a private copy of the session options in dry-run mode.
This supplies the shell preview and the F7 confirmation counts without
holding the writer lock during user input. The eventual write checks that
the original index is still current. Both interfaces rebuild their path
list after publication.

### Record schemas

A regular-file entry contains `path`, `blob_id`, optional `revision`, and the flattened `FileStats`
fields `owner`, `group`, `size`, `mode`, and `mtime`. A symlink replaces `blob_id`
with `target`. There is no separate JSON type discriminator: these fields
identify the concrete type.

For directory sources, owner/group are names looked up from source UID/GID.
Tar sources use header `Uname`/`Gname`, falling back to decimal UID/GID strings.
File and blob sizes are decimal strings to avoid JSON number precision loss.
`mode` is the numeric Go `fs.FileMode`, including type bits; `mtime` is a time
string. Private parsed-size caches are not serialized.

A blob descriptor contains `id`, `size`, and `blocks`, where `blocks` is an
ordered array of block IDs. A block's original byte length is a `uint32`, with
the merge buffer size defined as `BlockSize = 1024 * 1024` bytes (1 MiB).
Ingestion reads chunks up to that size; the final chunk can be smaller. This is
fixed-size-buffer chunking, not content-defined chunking.

### IDs and version identity

Version 0 uses 16-character lowercase hexadecimal CRC64 values with the
ECMA polynomial. The table lists the hash inputs.

| ID | Bytes hashed, in order |
| --- | --- |
| Block | Original uncompressed block contents. |
| Blob | Concatenated ASCII block IDs, preserving order and repetitions. |
| Regular-file entry | `regularfile`, relative path, then the metadata representation below. |
| Symlink entry | `symlink`, relative path, metadata representation, then target text. |

The metadata hash input concatenates owner, group, and decimal size strings,
then little-endian `uint32` mode and little-endian `uint32(mtime.Unix())`.
Strings are not length-prefixed. Stored times can have nanoseconds, but the
hash uses seconds and truncates the Unix time to 32 bits.

The original regular-file entry ID excludes `blob_id`. Version records
without a `revision` field retain this ID. When a new regular-file version
shares its metadata within the same second or ties an exact modification time,
`resolveFileVersion` allocates the next revision for that path from matching
records, including pending single-pass members. For a positive revision, the
ID also hashes a NUL byte followed by `revision:R:S:N:B`, where R is the
decimal revision, S the full Unix seconds, N the fractional nanoseconds and B
the blob ID. The optional JSON field is an unsigned 32-bit integer. Use an
updated reader for these entries, especially before repair or rebuilding.
Existing IDs and block and blob formats stay unchanged. A single optional
`current` bit in the index resolves equal-time reversions to an already
saved payload. It precedes the revision and ID tie breaks. This preference
is omitted from immutable descriptors and has no effect on their IDs.

Block sharing assumes equal CRC64 IDs identify equal data; there is no
secondary cryptographic digest or content comparison on an existing ID. CRC64
is a checksum, not an authentication or collision-resistant security mechanism.
Reordering blocks changes a blob ID; repeating a block adds another occurrence
to the sequence. An empty file has an empty block list and a zero CRC64 blob ID.

### Version 1 object identity and migration

Version 1 uses 64 lowercase hexadecimal SHA-256 digits. Blocks hash the
uncompressed bytes. Blobs hash the ordered, concatenated ASCII block IDs,
including repetitions. A zero-length file uses SHA-256 of the empty string
as its blob ID. For entries, [`entryID`](../internal/fs/identity.go)
writes unsigned 64-bit big-endian integers and strings prefixed by their
byte length in that same encoding. Regular files start with `file`, blob
ID and revision. Symlinks start with `symlink` and target. Both then write
path, owner, group, decimal size string, mode, Unix seconds and nanoseconds
within the second. Unix seconds use their two's-complement bit pattern.
These hashes provide integrity checks. They do not authenticate the writer.

`merge --archive-version 1` selects version 1 for a new repository.
`migrate SOURCE` opens a version 0 source read-only, checks that the
destination is empty and validates each distinct source block once.
It remaps ordered block lists and regular-file blob references, checks
descriptors against the source index, then writes new entry IDs. It
rechecks the source root digest and journal before a single destination
commit. A dry run validates the same graph without publishing. The original
generation history, backups and unindexed files remain in the source.

### Physical layout and gzip encoding

Filesystem code passes canonical keys such as `blocks/0123456789abcdef` to
storage. The local backend maps that key to:

```text
ARCHIVE/
├── superblock.json.gz
├── superblock.json.gz.bak          Optional previous normal index
├── superblock.json.gz.fsck.bak     Optional pre-repair index
├── rebuilt_superblock.json         Optional reconstructed index, gzip encoded
├── blocks/0123/4567/89ab/cdef
├── blobs/<4 hex>/<4 hex>/<4 hex>/<4 hex>
└── entries/<4 hex>/<4 hex>/<4 hex>/<4 hex>
```

The diagram shows version 0. Both formats use the first twelve digits as
three directories of four characters each. The remaining digits form the
filename, four for version 0 or 52 for version 1. Version 1 also stores
its immutable index segments directly under `index/`. Object files have no `.gz` suffix but
are gzip-compressed. Block payloads are raw bytes; blob and entry payloads are
JSON. `dataWrite` places the uncompressed payload length as four little-endian
bytes in the gzip `Extra` field. Fsck expects exactly those four bytes and
checks the decoded length against them. The superblock uses a separate gzip
JSON writer and does not use this custom field.

Gzip trailers provide their own checksum and length check, separate from
the object's CRC64 or SHA-256 identity. Optional repository encryption
wraps the compressed bytes.

### Repository encryption

A storage adapter handles encryption independently of `config encrypt`.
`erwtensoep.key` supports two layouts. The legacy 64-byte layout contains
`ERWTENC1`, a random 16-byte salt, a 24-byte nonce and a 16-byte tag for
empty plaintext. Its password-derived key also encrypts the objects.

New headers start with `ERWTENC1KEY2` and a random 16-byte identifier.
One to eight password slots wrap a random 32-byte data key. Each slot
stores a fresh 16-byte salt, 24-byte nonce, encrypted key and 16-byte tag.
The associated data binds each slot to the prefix and identifier. A final
nonce and tag authenticate the entire ordered header using the data key.
The fixed password derivation uses Argon2id with three passes, 64 MiB and
four lanes. A writer installs or rechecks the header under the lock.

`passwd` rewraps the same object key under the new password. `--add`
retains earlier slots. Converting a legacy header keeps the original object
key. Rotation rechecks the exact original header and pending journal before
the atomic replacement. Old header backups remain sensitive. A new data
key requires copying the repository into a fresh encrypted destination.

Each normal object stores `ERWTENC1`, a fresh 24-byte nonce and the
XChaCha20-Poly1305 ciphertext with its 16-byte tag. Associated data is
`ERWTENC1`, a single zero byte and the canonical storage key. Swapping
objects between names therefore fails authentication. Index backups,
rebuild candidates and snapshot catalogs have their own names and nonces.
Verification precedes decompression. Data reads buffer one encrypted
object at a time per reader. The block size limit also bounds encrypted
block reads. Index and object IDs refer to the bytes before encryption.
Storage statistics count the physical sizes, including encryption overhead.

The transaction journal starts with `ERWTENC1` and a raw base64-encoded
sealed header followed by LF. Each appended local intent has its own nonce
and tag, bound to that header and its zero-based position. A partial last
line precedes the corresponding object creation and can be ignored. Each S3 or Azure
journal batch is encrypted separately and bound to its storage key. S3
keeps its conditional index writes and transaction ownership tags. Lock
claims, physical object keys, sizes and equality remain visible. Object
authentication does not prevent deletion or replay of an older repository.

`merge_repo` streams missing blocks through the client whenever either
repository is encrypted. The destination applies its own storage policy,
independently of the source. Physical `compare` bypasses this adapter,
so it can compare a directory to a tar copy without the repository password.

## Storage abstraction

[`storage.Backend`](../internal/storage/backend.go) defines five operations:

```go
LockWriter(context.Context) (*WriterLock, error)
GetBlob(key string) (io.ReadCloser, error)
PutBlob(key string, data []byte) error
DeleteBlob(key string) error
ListBlobs(prefix string, fn func(key string) error) error
```

Here “blob” means any backend object, including entries, blocks, and indexes;
it is broader than an archive `fs.Blob`. Callers own and must close returned
readers. Keys are backend-relative; storage handles physical fan-out.

`LocalBackend` validates relative keys, creates directories with mode `0700`,
and writes objects using a temporary file in the destination directory. It
writes, syncs, and closes that file, then renames it into place. Temporary files
use mode `0600`. This avoids truncating an old index on a failed replacement.
Root-level replacements, including journal and index writes, also sync
the repository directory.

`DeleteBlob` resolves each fan-out directory with `openat` and `O_NOFOLLOW`.
It uses `unlinkat` to remove the object and prune empty directories from the
leaf toward the archive root, stopping at a nonempty directory. Empty category roots can disappear; the
archive root remains. Later writes recreate needed directories.

`ListBlobs` maps recognized fan-out paths back to canonical keys and sorts
them before callbacks. Ordinary enumeration hides misplaced physical objects.
The optional `ArchiveInspector` interface adds full layout inventory, removal
of invalid physical objects, and empty-directory pruning. Local inventory
uses `Lstat`, does not follow symlinks, and records wholly empty directory
trees in child-before-parent order. Backends without that interface fall back
to enumerating canonical objects for fsck, with no physical-layout repair.

`storage.BlobSize` uses an optional `BlobSize(string) (int64, error)` method.
Local storage uses `Stat`, S3 uses `HeadObject`, Azure uses `GetProperties`, tar uses the member index and
memory storage reports buffer length. Other backends fall back to reading
and counting the object bytes, then closing the reader.

`storage.BlobExists` uses a backend existence probe or size lookup when
available. Its fallback opens and closes without reading the payload. Only
a missing key permits creation. Other errors stop the write. An unindexed
object still requires full validation before reuse. `storage.ListBlobSizes`
uses the optional `SizeLister` interface to stream canonical keys with their
stored lengths. Both operations work through a read-only view.

`MemoryBackend` is an in-process, mutex-protected object store used by tests and
development. It does not persist across executable invocations. Its thread
safety does not make a `Superblock` safe for concurrent mutation.

`BlobReader` is sufficient for validating individual objects. `ObjectReader`
adds listing, and `ObjectWriter` groups mutations and locking. Optional
interfaces cover native copy, conditional publication, transaction claims,
journal append, streaming key enumeration and batch deletion. Encrypted
adapters preserve conditional publication and transaction ownership while
requiring client-side re-encryption when copying between repositories.

### Read-only capability

`storage.IsReadOnly` queries an optional `ReadOnly() bool` capability. Packed
storage reports it inherently. `storage.AsReadOnly` wraps any backend while
preserving object reads, sorted listing, size queries, and physical inventory.
It denies `PutBlob`, `DeleteBlob`, `RemoveInvalidArchivePath`, and directory
pruning with `storage.ErrReadOnly`. `ensureStorage` applies the wrapper for
library callers as well as command initialization. High-level mutation methods
check the capability before changing in-memory indexes or reading write inputs.
Read-only fsck reports proposals but its `Repair` method refuses execution.
The interactive command registry records each handler's write-access requirement.
The dispatcher checks it before glob expansion or invoking a write handler;
explicit help requests remain available. The `rm` and `tombstone` handlers
and the storage API retain their own write checks. `tombstone list` is a
read-only query recognized before expansion.

### Tar repository storage

`TarBackend` indexes a plain tar's regular-member payload offsets, sizes, and
types in a map keyed by physical repository-relative paths. It shares path,
prefix and trailing-padding rules with tar import/verification via
`internal/tarutil`. Forward and chained hard links resolve to payload ranges;
duplicates, unsafe paths, invalid links and sparse members are rejected.
Directory records are ignored. Special files and symlinks are not readable
objects and are reported as invalid storage layout by inspection.

The initial scan retains `os.File` seeking so `archive/tar.Reader` can skip
payloads. Gzip containers are explicitly rejected; no temporary extraction or
sidecar index is used. Each `GetBlob` opens the tar read-only, checks inode,
size and modification time against the indexed file, then returns a bounded
`io.SectionReader` with its own file handle, closed by the caller. Independent
readers cannot interfere with one another's offsets. `BlobSize` uses indexed
sizes. Listings and inventory validate the source and translate the same
fan-out layout used by local, S3 and Azure backends. The tar must stay idle during use.
Memory scales with member paths and metadata, not stored payload bytes; the
superblock is still loaded into memory by ordinary repository commands.

### ZIP and compressed tar storage

The `zip://` backend indexes validated central-directory members. A shared
open file provides independent member readers including ZIP checksum
verification on complete reads. `tgz://` decompresses into a private
temporary file, consumes the gzip trailer and indexes it as a plain tar.
The name is removed before the backend is returned. The descriptor stays
open until close, context cancellation or process exit. The containing
file's identity, size and modification time are checked on subsequent reads.
Neither backend creates member paths on disk. Physical comparison can
walk ZIP files and stream gzip tars without staging the tar.

### Azure Blob Storage

[`azure_config.go`](../internal/storage/azure_config.go) parses
`azure://account/container[/prefix]` and selects settings by account.
The service endpoint defaults to `https://<account>.blob.core.windows.net`.
The container must exist. Shared Key, SAS and Microsoft Entra ID use the
Azure SDK's corresponding container client constructors. A single lazy
client is shared across context-scoped views. The HTTP client refuses
redirects. Diagnostics retain status and service error codes while omitting
signed URLs, request headers and response bodies.

[`AzureBackend`](../internal/storage/azure.go) uses block blobs under the
prefix, with the same fan-out mapping as S3 and local storage. One upload
installs each object. The configured access tier applies only to new
`blocks/` uploads. A download returns its own ETag. Only `BlobNotFound`
means a missing object. Authorization errors and missing containers stop
the operation. Flat paginated listings verify the prefix, markers and
sizes before exposing results. [`remote.go`](../internal/storage/remote.go)
maps physical names to logical keys and builds repair inventories.
`compare` walks physical names directly. Copies to or from Azure use the
existing streamed transfer path on the client.

[`azure_writer.go`](../internal/storage/azure_writer.go) coordinates writers
with [finite blob leases](https://learn.microsoft.com/en-us/rest/api/storageservices/lease-blob).
The first writer conditionally creates a zero-byte `.erwtensoep-azure-lock`
blob. It remains after release and is excluded from physical comparisons
and destination emptiness checks. Writers lease this control blob first,
then lease the current `superblock.json.gz` if it exists. Creation uses
`If-None-Match: *`. Replacing an existing index supplies its lease ID and
the original ETag. The background worker renews 60-second leases every 20
seconds, including during rollback. Explicit ownership checks renew them
too. Expiry or a failed renewal cancels in-flight writes and blocks further
mutations under that lock. `recover --list-locks` reads lease status from
blob properties. S3 claim receipts and manual claim release are independent.

Azure and S3 opt into [batched journals](#s3-and-azure-transaction-batches)
independently of their lock types. [Blob Batch](https://learn.microsoft.com/en-us/rest/api/storageservices/blob-batch)
can partially succeed, so cleanup checks response counts and each subrequest
before removing the journal. A missing blob is already clean. Unsupported
batch operations fall back to individual deletes.

### S3-compatible storage

[`S3Backend`](../internal/storage/s3.go) implements both `Backend` and
`ArchiveInspector`, plus `SizeLister`, `BlobExists` and `BlobSize`. It does not depend on
AWS-specific account discovery. Repository and comparison opens pass the
archive URI and `storage.S3Options` to the same client constructor.

The URI parser separates the bucket from a URL-decoded prefix. A single
trailing slash is accepted; ambiguous empty/dot components, URL credentials,
queries, fragments, backslashes, and control characters are rejected. The
backend retains either an empty prefix or one ending in `/`. Every request is
scoped to that exact prefix boundary, so `work/` never includes `work-old/`.
Normal object keys reject absolute and traversal paths before any request.

The S3 physical layout matches local storage. For example:

```text
Archive:       s3://bucket/backups/work
Canonical key: blocks/0123456789abcdef
S3 object key: backups/work/blocks/0123/4567/89ab/cdef
Index key:     backups/work/superblock.json.gz
```

Object bytes and JSON/gzip schemas are unchanged. Copying all archive files
with their relative paths preserved therefore preserves the format between
local storage and an S3 prefix. To transfer indexed versions between
backends, use [`merge_repo`](#repository-merges). Keep both repositories idle.

The SDK uses an explicit `BaseEndpoint` and `UsePathStyle: true`, keeping the
bucket in the request path rather than adding it to a custom hostname. A
provider-specific endpoint and signing region are independent settings. This
uses the SDK's supported endpoint customization API.
[AWS SDK endpoint configuration](https://docs.aws.amazon.com/sdk-for-go/v2/developer-guide/configure-endpoints.html)

Client construction looks up the parsed bucket name in `s3-buckets`.
Explicit flags override the selected bucket's server and region independently.
Omitted fields inherit the shared defaults. When present, `credentials` must
supply both `access-key` and `secret-key`. A leading
`$` causes a single environment lookup for the rest of the string. Missing
or empty values fail before a request. A bucket without configured credentials uses
`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, and optional `AWS_SESSION_TOKEN`.
The SDK receives a cached provider for each client. This lets `compare`
select independent credentials without modifying the process environment.
For encrypted pairs, `applyConfig` installs an `S3Credentials.Load` callback
before merging the settings. Only the provider selected for a signed request
calls it. A shared `sync.Once` derives the cipher once per invocation, even
for concurrent clients. Both this callback and `config encrypt` use
`configPassword`. An explicit `--config-password-file` wins over
`ERWTENSOEP_CONFIG_PASSWORD`. The shared password file reader bounds input
to 64 KiB and strips one trailing line ending. Environment values are used
verbatim. A selected source must provide a nonempty password. With neither
source specified, `term.ReadPassword` requires a terminal and new passwords
require confirmation. The configuration and repository passwords are
selected independently. Neither source is part of the JSON configuration.
The options exclude credentials from JSON serialization, and the archive
index contains no credential settings. Environment changes require a new
client. Signing-region precedence is
explicit/configured region, `AWS_REGION`, `AWS_DEFAULT_REGION`, then `us-east-1`.

The endpoint is mandatory even for AWS, and accepts HTTP(S) origins without
userinfo, a bucket/path, query, or fragment. HTTP supports local test servers;
hosted-provider examples use HTTPS. The HTTP client has a two-minute timeout
per attempt and refuses redirects. SDK retry attempts are capped at three.
Requests use Signature Version 4. Optional request/response checksums are set
to `WhenRequired` to avoid automatically requiring checksum trailers and
`aws-chunked` transfers from third-party services; archive gzip and object ID
validation remains in the filesystem layer.

| Backend method | S3 operation and behavior |
| --- | --- |
| `GetBlob` | `GetObject`; return the streaming response body for the caller to close. |
| `PutBlob` | `PutObject` with a seekable byte reader and known content length. No multipart upload or separate temporary object. |
| `BlockCopier.Copy` | Try [`CopyObject`](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CopyObject.html) for a missing block on the same endpoint. Fall back to `GetObject` and `PutObject` with separate clients. |
| `DeleteBlob` | `DeleteObject` for the current object; absence is idempotent. |
| `BlobExists` | `HeadObject` to check for a key without reading the payload. |
| `BlobSize` | `HeadObject` and validate the returned content length. |
| `ListBlobSizes` | Stream canonical logical keys and sizes from paginated `ListObjectsV2` responses. |
| `ListBlobs` | `ListObjectsV2` with prefix and continuation tokens, then map valid fan-out paths to canonical keys and sort. |

List results are checked against the requested prefix before use. Truncated
responses must provide a nonempty, previously unseen continuation token;
otherwise the operation fails rather than returning a partial inventory that
fsck might mistake for missing data. All pages are consumed before ordinary
listing callbacks run. The implementation uses the standard API's pagination
contract. [ListObjectsV2](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html)

Missing-object responses become `os.PathError` wrapping `os.ErrNotExist`,
preserving normal empty-archive and missing-block behavior. Explicit
`NoSuchBucket` errors remain operational errors. Access denied, signing,
transport, and listing failures propagate; they must not turn into corruption
deletions. A bare 404 object/HEAD response maps to a missing object; HEAD errors
can omit the detailed service error code.
[HeadObject error behavior](https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadObject.html)

Inspection lists the reserved `blocks/`, `blobs/`, and `entries/` categories,
reporting invalid physical keys, including folder markers. Repair deletes exact
invalid keys without path-cleaning them into different objects. S3 has no real
directories, so `EmptyDirs` stays empty and `PruneEmptyArchiveDirs` is a no-op.
Bucket/prefix creation, provider policy management, and deleting historical S3
object version IDs are outside the backend. `stats` measures current referenced
objects, not noncurrent versions retained by a provider.

The implementation targets general-purpose S3 buckets and compatible providers
with path-style access and the operations above. S3 Express directory buckets,
access-point routing, and provider-specific authentication modes are not part
of this backend.

## Structured progress and cancellation

[`progress.Event`](../internal/progress/progress.go) describes a phase and
its counters independently of output formatting. Set `fs.Options.Context`
and `fs.Options.Progress` for repository operations. Physical comparison
and tar indexing accept `Context` and `Events` on their respective options.
For instance, a caller can stop after a file reaches a size threshold.

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()
opts.Context = ctx
opts.Progress = func(e progress.Event) {
    if e.Phase == "read" && e.Bytes >= limit {
        cancel()
    }
}
```

Set the context before opening the repository. A nil context defaults to
`context.Background()` and a nil reporter produces no output. Callbacks
run synchronously. They should return promptly and avoid reentering the
operation. The command layer owns terminal formatting, throttling, JSON
encoding, process signals and exit codes. The `mc` status line displays
restore, move and cleanup counts. See [CLI event fields](user-manual.md#progress-and-cancellation).

The [superblock loader](../internal/fs/superblock_source.go) brackets each
load with `load_index` events, starting before the backend read and ending
on every return. It reports bytes at MiB intervals without querying the
object size. For version 0 it reports every 4,096 records and the final count.
Each group of versions at one path counts once. For version 1 it reports each
processed segment, excluding the separately loaded snapshot catalog.
The [terminal indicator](../cmd/index_progress.go) refreshes every 150 ms
even during a blocking read. The end event waits for the renderer to clear
the line before a prompt or full-screen view takes over. Quiet mode, JSON
progress and redirected standard error bypass the renderer.

The CLI writes [merge error logs](../cmd/merge_log.go) on demand under
`/tmp`. The `merge` command forwards progress events to the usual reporter
and records individual error diagnostics as they arrive. Both `merge` and
`merge_repo` also record errors returned by the operation before closing
the log. Logging failures preserve the original exit status. Direct calls
to the repository library leave logging to the caller.

`storage.WithContext` scopes a backend to the operation while preserving
the concrete implementation for locking, hard links and native S3 copies.
S3 and Azure reads, writes, listings, conditional index PUTs and S3 copies
receive the operation context. Directory walks, streaming comparisons,
tar scans, file reads and validation loops check for cancellation between
units of work. A blocking local system call may have to return first.

Cancellation stops normal work. An ambiguous PUT still requires index
readback. Rollback, final journal removal and release of S3 claims or Azure leases use
independent, bounded contexts so the canceled request cannot prevent cleanup.
Pending cleanup after publication remains recoverable. Readers can test
`errors.Is(err, context.Canceled)` even when another error occurred during
cleanup.

## Repository transactions and recovery

[`transaction.go`](../internal/fs/transaction.go) coordinates index writers.
Local writers take a nonblocking exclusive `flock` on the repository directory
inode. Memory stores use a separate writer mutex. Read-only stores refuse the
lock. A preview can simulate changes without acquiring a lock or writing data.

Each S3 writer creates a random claim below `.erwtensoep-writers/` and
requires a strongly consistent prefix listing showing only its own claim.
Contenders may both back off. Each normally removes its own claim. A writer
checks its claim again before publication and cleanup. Only recovery can
reclaim a [verified stale local claim](#same-machine-s3-recovery).

1. Acquire the writer lock, resolve or reject pending recovery and compare the SHA-256
   digest of the stored index with the bytes originally opened. A missing
   index is a distinct state. Work against a private index until publication.
2. Before installing new objects, write a `.erwtensoep.transaction` header.
   Local writers append and sync each key before installation. S3 and Azure writers
   record batches of new keys before issuing PUT or CopyObject requests.
   Each checkpoint flushes all pending writes before preparing the index.
3. Recheck the original index and back it up if present. Backup failure
   aborts publication. Record the intended index digest and the sets of new
   and retired objects before publishing a change that needs cleanup.
4. Replace the index atomically. S3 and Azure use `If-None-Match: *` for creation and
   `If-Match` with the original GET's ETag for replacement. For Hetzner
   (`*.your-objectstorage.com`), conditional PUTs send hexadecimal ETags
   without the surrounding quotes expected on GET. This also applies to
   heartbeat updates. Other endpoints retain the original value. If an S3 provider
   lacks ETags or explicitly rejects conditional writes as unimplemented,
   the claim and another index comparison guard the write. A failed
   precondition never triggers an unconditional retry.
5. On a failed acknowledgement, read back the exact index. A matching new
   digest confirms success. An unchanged original allows rollback. Preserve
   all objects when the outcome is uncertain. After confirmation, update the
   live generation, delete retired objects, clear the journal and release
   the lock. A cleanup failure leaves a pending journal on persistent stores.

[`recover`](../internal/fs/recovery.go) verifies the journal against the
active index under the same lock. It refuses unexpected index changes,
invalid object IDs and any replay that could delete an indexed object.
If an interrupted repair left its original damaged index active, recovery
preserves all objects for a new fsck inspection. Recovery preserves the active archive format.

`merge` and `merge_repo` replay pending destination journals by default.
`--no-auto-recover` or `"auto-recover": false` restores the behavior of
stopping on a pending journal. Each writer checks the journal under
the destination lock. If recovery is enabled, the merge uses the same
validation and cleanup as `recover` against the opened index, rechecking
the lock and stored index before deletion. It keeps that lock through
staging and publication. A failed replay stops the merge before staging.
An import with no missing versions checks for a destination journal
before acquiring a lock and rechecks under the lock if one was found.
Recovery never applies to the source or to a dry run.

### Same-machine S3 recovery

[`writer.go`](../internal/storage/writer.go) publishes a versioned JSON
claim containing the random ID, host, PID, process start, operation, creation
time and heartbeat. Machine and boot IDs are hashed with the claim ID.
These fields remain visible outside repository encryption. Token-only
claims from older versions remain valid for explicit release. A heartbeat
goroutine attempts a conditional PUT every 30 seconds, using the claim's
ETag. It stops before normal release. Missing ETags or unsupported
preconditions leave the timestamp unchanged. There is no unconditional
heartbeat fallback.

[`writer_local.go`](../internal/storage/writer_local.go) takes a nonblocking
exclusive `flock` on a directory under `os.UserCacheDir()/erwtensoep/writers/`
scoped to the endpoint, bucket and prefix. A per-claim file binds the
immutable owner fields to this host. Before sending the first overlapping
mutating HTTP request, the shared S3 client writes and syncs a pending
marker. It clears the marker after the last confirmed response. This covers
retries, concurrent uploads, copies, index publication and cleanup. Losing
an acknowledgement or stopping during a mutation leaves evidence that a
request could still take effect. Missing or uncertain evidence prevents
automatic release.

Only `recover` and merges with automatic recovery enabled can take over
an abandoned claim. [`writer_claim.go`](../internal/storage/writer_claim.go)
requires the local lock, matching machine and receipt, a heartbeat at least
60 seconds old, and evidence of a reboot, process exit or PID reuse.
Linux checks the boot ID and process start ticks in `/proc`. macOS checks
the boot session and process start time via `sysctl`. The claimant re-reads
each stale claim before removing it and requires a fresh listing showing
exclusive ownership before accessing the journal. A second host cannot
take over solely on the basis of elapsed time. Successful takeovers emit
a `reclaimed` progress event for each released claim ID.

`recover --list-locks` lists just the writer prefix and reads claim objects
without taking a writer lock or opening the index. For manual recovery,
`recover --release-lock CLAIM` still accepts an exact ID, including an
older claim. It refuses an active local writer.

### S3 and Azure transaction batches

[`batch_journal.go`](../internal/fs/batch_journal.go) groups up to 128 new keys
across files, with an 8 MiB limit on buffered payload bytes. A larger
individual object goes in its own batch. Server-side copies queue a transfer
operation. The writer checks for existing objects before recording intent,
so reused objects stay out of rollback. A batch may include blocks, blob
and entry descriptors, index segments and snapshot catalogs. A failed batch
aborts the current transaction, including any earlier files in that batch.
Previously published checkpoints remain intact.

The object storage staging header contains a `batches` object starting at `count: 0`.
For each batch, the writer stores a JSON array of logical keys at
`.erwtensoep-transactions/<transaction-id>/<number>`, numbering pages from
`00000001`. It then replaces the header with the new count and digest.
The digest is SHA-256 of the transaction ID, the previous digest (initially
empty), and the exact page bytes, concatenated in that order. IDs and digests
use hexadecimal text. Only after both writes succeed can the batch start
uploading. Updating the staging header never rewrites earlier key lists.

If staging stops, `recover` reads the numbered pages and checks the complete
digest chain before validating deletion candidates against the active index
and snapshots. Missing or corrupt pages stop recovery. Recorded keys may
include uploads that never started. Deleting an absent key is harmless.
The prepared header contains the complete `created` and `retire` lists,
so recovery after preparation needs no page reads.

Rollback and recovery use S3 `DeleteObjects` for up to 1,000 validated keys
or Azure Blob Batch for up to 256 keys per request. A per-key error, even in a successful HTTP response, stops
cleanup and leaves the journal available for retry. If multi-delete is
unavailable, cleanup falls back to individual deletes. The one-minute
rollback deadline is independent of the original operation. Explicit
recovery can continue beyond that deadline.

After a staging rollback, recovery sets `batches.cleaning` before deleting
recorded pages. A retry can then finish cleanup even if some pages are gone.
Cleanup lists only the current transaction's page prefix. This also finds
a page written just before a header update. Where supported, S3 deletes
up to 1,000 pages per request and Azure deletes up to 256. The writer removes the main journal last.
Each new transaction, including the one after a merge checkpoint, gets
its own ID and page sequence.

For a legacy S3 staging header without `batches`, recovery still lists
`blocks/`, `blobs/`, `entries/` and `index/` and checks each object's
`erwtensoep-transaction` metadata with HEAD. Older prepared journals use
their existing cleanup lists directly. Local journal replay is unchanged.

### Maintenance and recovery

`recover --restore-index` opens a candidate using its own authenticated
storage key, validates its index, then checks every referenced descriptor,
block, and historical segment under the writer lock. A valid active root is
saved under `superblock.json.gz.recovery.bak` before promotion.

`reachable` computes the live and historical object union. `gc` adds all
available backup roots and stops on an unreadable index. It only deletes
canonical unreachable objects after confirming the generation. S3 handles
up to 1,000 keys per batch and Azure handles up to 256. Both check
individual errors and can fall back to single-key deletion. `prune` recomputes references after applying the
version and snapshot policies, then publishes via the transaction journal.

`heal` validates replacement bytes against the target descriptors. A donor
segment can supply a missing partition only when it matches the requested
digest. The command checks the entire proposed plan before applying
independent atomic object replacements. `replicate` plans a union, preserves
destination-only versions, copies missing historical segments, and publishes
a merged catalog and live index together. It rechecks the source generation
and pending journal before commit.

### Index serialization

[`writeIndex`](../internal/fs/index_write.go) emits version 0 JSON one
record at a time into gzip, sorting the keys of one section at a time.
The encoder keeps the original field order, escaping and final newline.
The compressed index remains buffered for publication. A regression test
compares the JSON bytes with the standard library's whole-index encoding.

## Merge pipeline

The command loads the superblock and calls `Merge` for each source argument.
`Merge` stats the source: directories use the recursive walker; regular files
with case-insensitive `.tar`, `.tar.gz`, or `.tgz` suffixes use the tar importer.
Other standalone files are rejected. An explicit tar source prints a `WARNING`
on stderr explaining that its members, rather than the container, will be
archived. Detection occurs only at the source boundary: the directory walker
and tar importer do not recursively expand tar files they encounter. The
command publishes each source separately, preserving completed entries
when a later source returns an error. The recursive walker:

1. Resolves the source root to an absolute host path and checks for archive
   directories to skip.
2. Reads `.erwtensoep` patterns in each directory, inheriting parent patterns.
   `path.Match` applies globs to each child basename. Leading-slash rules
   are exact paths rooted at the containing directory. Both the directory
   and tar readers use `parseIgnorePatterns` for these rules.
3. Recurses into directories, captures symlinks without following them, and
   skips sockets, named pipes, and device files.
4. Computes a relative path and `FileStats`. Regular files outside inclusive
   size limits are skipped.
5. Applies the change-detection policy. `fast` compares metadata at whole
   seconds and `precise` uses full timestamps. Both can skip reading an
   unchanged directory file. The default `content` mode reads all eligible
   files and requires matching metadata and blob ID to reuse a version.
6. Hashes each chunk, reuses known blocks and writes missing compressed
   blocks and blob descriptors. New versions receive an entry descriptor
   and an index record.

Both tar modes and directory imports share `resolveFileVersion`.
`readBlob` uses `io.ReadFull` to give fixed 1 MiB block boundaries plus a
final partial block. This makes blob IDs independent of gzip/tar reader
chunk sizes. The total length must match the saved file size before a
blob descriptor is accepted. File contents remain streamed.

An unreadable directory or exclusion file skips the affected subtree and
counts as a processing failure. The command saves completed work and returns
status 2 on partial success. Failure to save the final index returns 1.
`exitCode` maps wrapped errors to statuses, including 3 for detected
discrepancies and 130 for a canceled archive command.

### Bounded block processing

[`workQueue`](../internal/fs/workers.go) runs at most `Options.Workers`
operations at once. The CLI accepts 1 through 64 and defaults to 1.
Library callers can leave the field at zero for the same serial behavior.
The serial path runs inline. At higher limits the producer waits for the
oldest result when the window fills, bounding both pending work and
out-of-order results. A backend supplied by a caller must support concurrent
object operations when using multiple workers.

The reader splits, hashes and deduplicates blocks in order. A pending ID
prevents duplicate work before a prior result reaches the index. Workers
validate existing objects or compress and store missing ones. Each worker
owns its input buffer until it finishes. The transaction serializes
local journal appends and remote batch assembly. S3 and Azure uploads run in a bounded
worker queue after the batch is durable. The caller applies results in submission
order, including byte counters, index changes and progress callbacks.
All outstanding writes finish before cleanup, checkpoint or publication.
The same queue handles repository transfers and full verification.

### Tar sources

`mergeTar` opens a local source once. By default it seeks back to the start
after validation for a second pass. `readTar` accepts a forward-only reader,
wraps `.tar.gz`/`.tgz` input in `gzip.Reader`, then uses
`archive/tar.Reader` for headers and member payloads. Every payload is consumed,
including skipped members, and the decompressed stream is drained past tar EOF
to validate the gzip trailer. The reader checks the merge cancellation flag.

Both modes use `scanTar` to retain member headers and read regular `.erwtensoep` payloads
into a directory-to-pattern map. Names are normalized with POSIX path rules;
absolute names, NULs, and any `..` component are rejected. A `.` directory
header is accepted but does not become an entry. Symlink target text is retained
without host filesystem resolution. No member is ever extracted to a host path.

Hard links bind to the most recent preceding target with that name, or the
first subsequent one if the target has not yet appeared. Chains are resolved to
regular members; missing targets, cycles, and targets of other types are errors
for included links. After the full stream validates, inherited exclusion rules
are evaluated independently of header order. The last regular `.erwtensoep`
member at a directory determines its rules. Needed payloads include data for
included hard links whose target path is excluded. Content detection reads the target even for an existing alias so changes
with preserved timestamps are detected.

Member records retain imported metadata and hard-link relationships. The
two-pass importer hashes the raw bytes consumed by each `tar.Reader.Next`,
including padding, PAX records and GNU extension headers. This avoids keeping
complete headers and extension maps. Single-pass imports skip header hashing.
The default second pass checks these digests and streams
needed regular members into the ordinary block/blob pipeline. Tar metadata uses
header permissions, mtime, and owner/group names (or numeric strings). Symlink
size is the target-text length. Hard links are written after their payloads are
available, as regular entries using the link header's metadata and target's
logical size and blob ID. The backend requires no tar-specific changes.
Directories are implicit; unsupported special members are skipped with a warning.

Preflight validation detects damage present before import. A changing source,
an interruption or a later error can still leave completed files published.
Headers, exclusion-file
contents, and hard-link relationships consume memory proportional to the input
metadata. By default tar payloads are read twice and gzip inputs are decompressed twice.
The reader tracks the current member and counts bytes after decompression,
including tar headers and padding. Each pass reports progress on stderr
at the first file and then about every two seconds, even within a large file.

With `merge --single_pass`, `scanTar` streams size-eligible regular files
through the same block reader during validation. `tarImport` stages distinct
missing blocks under their normal keys, tracking which objects it created.
Payload processing keeps only the blocks being processed and the exclusion
files in memory. Excluded data may be uploaded to S3 or Azure before the rules are known.

After the stream validates, the importer selects versions using the final
rules, processes hard links after regular members and writes only the retained
blob and entry descriptors. It deletes unused new blocks and merges the
selected metadata into the working index. Until then, the destination index
maps stay unchanged. On failure, the transaction rolls back new objects for the
current source, preserving pre-existing data including unindexed objects.

### Checkpoints and interruption

Imports trust indexed blocks and validate existing unindexed objects before
reuse. `fsck` validates all stored content.

`dataWrite` tracks uncompressed bytes written for objects, including descriptor
JSON. `maybeWrite` checks the threshold after directory-source regular files and
two-pass tar members. A staged payload needed only by a later hard link
delays checkpoints until the aliases are resolved. A single-pass tar skips
these checkpoints until the stream validates. The default CLI threshold is
1,000,000,000 bytes. Each checkpoint publishes a new generation, resets the
byte counter and starts a fresh rollback plan under the same writer lock.
Each source commits any outstanding completed work before returning.

Dry runs use an isolated working view and suppress object and index writes.
Interruptions and checkpoint failures stop the import and roll back the
unpublished staging set. Earlier checkpoints remain committed. Recoverable
file errors can still produce a partial successful import with status 2.

### Repository merges

`MergeRepositories` uses the checked index decoder shared with fsck.
It validates the metadata, version IDs, ordered block lists, sizes and
references without scanning block payloads. It opens the source read-only,
including support for the legacy plain index. Only a writable destination
can start with a missing index.

The merge plans a union of saved versions before writing. Versions with
the same ID must agree on path, type, hashed metadata and blob ID or link
target. For legacy entry IDs it retains the destination timestamp when
only the fractional seconds differ and the content matches. The plan checks missing blobs and their blocks for conflicts
before processing versions in path order, newest first within a path.
The progress callback announces each version before its first block transfer
or descriptor write. This includes symlinks and versions with no new blocks.
As each blob is processed, the in-memory destination index tracks staged
blocks so shared or repeated blocks are transferred or estimated only once.
Indexed objects are reused directly.
Unindexed destination objects at required keys are validated before reuse.
The merge requires matching archive versions. A new destination adopts
the source format. Block transfers rely on the repository's object IDs.
Use `verify` or `fsck` to check the contents independently.

`merge_repo --dry-run` uses the same plan and checks for reusable objects
before counting missing blocks. It skips destination directory creation,
object writes and index publication. `BlockCopier.Estimate` reads stored
sizes from file metadata, tar headers or S3 and Azure HEAD responses. It compares
the source file's device with the nearest existing destination directory's
device and checks whether S3 endpoints match. The report separates logical
bytes, compressed bytes and estimated direct-copy bytes. No probe writes
are issued, so a real merge may fall back to copying more bytes.

`storage.BlockCopier` tries `os.Link` for local files unless `--copy_blocks`
is set. Only block files can share an inode. The local backend replaces
files atomically and deletes by unlinking. Memory stores can share immutable
entries. For S3 the destination client signs a copy request using the
URL-encoded physical source key. A temporary or unrecognized failure falls
back to a client copy for just that block. A permission denial or unsupported
operation disables further copy requests on that route for this invocation.
Cancellation stops the transfer. Direct copies use a separate bounded buffer
per active transfer, including reads from tar sources.

To overlap transfers across small files, `merge_repo` groups up to one version
per worker. The pending set spans the group. The caller stages missing
blocks, then blob descriptors and entry descriptors. On S3 and Azure, a journal
batch can span several groups. Workers can upload descriptors and copy
blocks concurrently once the batch is durable.

The destination waits for all transfers and requested verification to
finish. It backs up the original compressed index and publishes
the merged index once. An unchanged merge skips index publication. On a handled
failure, cleanup targets only objects added by this run. If publishing
fails, cleanup requires confirmation that the previous index is still active.
After an interruption or an ambiguous remote write, run `recover` and then `fsck -n`.

## Reading, browsing, and restoring

[`OpenRegularFile`](../internal/fs/read.go) returns an `io.ReadCloser` that walks
a blob's block sequence. It opens only one compressed block at a time, reads
through gzip, closes it at EOF, and advances to the next block. Early `Close`
releases the current block. This bounds open file descriptors and avoids
loading a whole archived file in memory. Version 0 checks the gzip
stream on full consumption. Version 1 verifies each complete block against
its SHA-256 ID and indexed size before returning any of its contents.

[`file PATH`](../cmd/file.go) looks up the exact path in a read-only
`fs.Index` and selects `Versions.Latest`. The shell uses its existing
`Superblock`. [`ReadFirstBlock`](../internal/fs/read.go) checks the file,
blob and first block sizes. It calls `copyCheckedBlock` on just the first
block ID, even if that block is short or repeated. This verifies the gzip
stream and content ID in both formats. Empty files require no data read.
Version 1 fetches only the relevant entry, blob and block partitions.

The [media decoders](../internal/media) receive the uncompressed bytes,
archive path and logical size. They have no storage access. Signature
detection distinguishes image and audio headers and ISO media containers.
A `.nef` suffix identifies Nikon files within the TIFF family. Image
inspection uses Go's `image.DecodeConfig` and
[`jotadrilo/exif`](https://github.com/jotadrilo/exif) for standard EXIF and GPS
fields. ID3 frame lengths and MP4 box sizes are checked against the available
slice. Complete child boxes can still be decoded when the enclosing movie
extends beyond the block. Both output modes use the same report. The text
formatter escapes control characters and sorts fields by key.

For a regular file, `mc` **F2 Info** uses the same first-block reader,
media decoders and metadata formatter. It scans the open superblock's
in-memory entries for matching `BlobID` values, excluding only the selected
path and version ID. It sorts matches by path and then newest first using
`CompareVersions`. Listing links reads no additional blocks and still works
if the selected file's first block cannot be read.

The CLI and `mc` share a sorted slice of archive path strings. Exact file
lookup selects the latest version using `Versions.Latest`.
Directory lookup uses binary search for a slash-delimited prefix.
Listing creates immediate children on demand and skips deeper subtrees by
searching for the end of each prefix. Each `mc` pane holds its current rows.
Bare lookup keys prefer file entries; slash-suffixed keys select directories,
and bare directory aliases exist where there is no file. Each parent has both
children when a collision exists. Traversal and directory-only operations use
the directory node; final bare file operands use the entry node. Top-level listing and
restore use the same ordering, including zero and negative timestamps.
Both top-level and interactive `ls` append `(N versions)` when a displayed
entry's path has multiple saved versions. Interactive listings use the exact
entry path to count versions, including a symlink's own history, and omit the
suffix for inferred directories. The suffix does not affect sorting.

`cmd/version_selection.go` implements the single-version chooser used by `cat`,
`more`, `du`, explicit-file `ls`, and both shell and top-level `restore`. It reuses the numbered
table with removal. `versionSelector` caches a choice (or skip) by exact index
path for one command, including repeated operands and symlink aliases. It never
changes the index or the default browsing view. `--latest` bypasses prompts;
otherwise single-version paths are automatic and multiple versions require one
number. Invalid answers retry. Empty input skips, while `q`, unanswered EOF, or
an I/O failure aborts collection before any operation output or restoration.
The chooser uses the shell's shared buffered reader in cooked mode, so answers
are separate from command history and pager keys.

File-command resolution accepts a selection callback before following a link,
so older link targets and file-to-link type changes remain accessible. Targets
stay inside the virtual archive and have independent choices when versioned.
Selection happens after choosing the file or directory object. An explicit
trailing slash never selects historical file versions at the directory path.
Navigation and completion use the latest versions. `du` collects choices for
multi-version paths before printing sizes, then walks one directory at a time.
It includes hidden files and excludes skipped entries. Display-depth limits do not
limit selection because deeper files contribute to totals. Directory listings
stay prompt-free; top-level pattern listings also show newest-version metadata.
CLI globs expand before command dispatch, so matching files become explicit
operands and receive the same selection as individually named files. Top-level
`ls` instead retains pattern arguments and only prompts for exact file operands.
Archive-wide statistics and integrity operations always include all versions.

[`versions FILE`](../cmd/cli_versions.go) resolves the operand against the
current archive directory, then reads all entries for that exact path from
`Superblock.Entries`. It sorts a separate slice using `CompareVersions`,
newest first, without modifying the index. `-r` reverses this order;
`-h` formats logical sizes. The table includes IDs, RFC3339 timestamps with
nanosecond precision when present, sizes, modes, paths, and symlink targets.
Final symlinks retain their own histories. Bare names expose saved file entries
even when a directory shares the path; explicit directory operands are rejected. Listing uses only index metadata and makes no block/blob reads,
so the same command works with local and S3 archives.

Path resolution walks components rather than blindly cleaning the entire path.
It enforces file-versus-directory checks, handles logical/physical navigation,
resolves absolute symlink targets at archive root, and stops after 40 symlink
expansions. The tokenizer preserves whether glob characters were quoted;
completion reuses partial parsing and quotes inserted path text as needed.
Completion offers both bare file and slash-suffixed directory candidates for
collisions. CLI glob expansion preserves both final operands, but deduplicates
traversal through a shared parent. Listings and usage output mark colliding
directories with `/` even without a classification flag.

`cat` and `more` use `OpenRegularFile`. Cat streams directly when no formatting
is requested; formatting runs over buffered bytes. More processes buffered
line fragments, allowing lines larger than its read buffer. Both input and
output must be terminals to enable paging and interactive editing.

The terminal editor uses `x/term.Terminal`, raw mode only while reading input,
and a shared buffered reader. A wrapper limits the editor's reads to one byte
so it cannot retain pager keys or subsequent commands. History implements the
terminal's newest-first interface over an oldest-first slice. Saves acquire a
nonblocking `flock` on a separate lock file, reread disk history, append pending
commands, trim to 100 entries, and atomically replace the JSON file. Malformed
history is preserved rather than overwritten. Lock/save failures retain pending
commands for a later retry. Piped sessions do not load or save history.

[`RestoreTargets`](../internal/fs/restore.go) expands restore patterns to sorted
index paths through `matchingPaths`, shared with `RemoveTargets`. Exact
non-glob file operands take precedence over descendants; trailing slashes
select descendants only. Bare names without exact entries select descendants.
Other patterns use the shared matcher; overlapping operands are deduplicated.
Unlike `RemoveTargets`, restore rejects selections containing an entry and any
of its descendants before version selection. `validateRestorePaths` checks
every selected path's ancestors against a set, including symlink ancestors;
checking adjacent sorted names alone would miss intervening siblings such as
`a-other` between `a` and `a/child`. `RestoreVersions` repeats this validation
for library callers before writing any output. The command collects one
version ID per path, then calls `RestoreVersions` with exact path/ID pairs.
`RestoreVersions` validates every selection before touching output files, sorts
paths, and writes under the output directory. The noninteractive `Restore`
API selects the newest version using the same ordering as the CLI.

[Interactive restore](../cmd/interactive_restore.go) resolves a single
archive node and selects its literal index paths. The shell collects version
choices before reading the host directory. F5 in `mc` uses `LatestVersions`.
Both call `RestoreVersionsFrom` with the selected node's archive parent and
the `skip` policy. Version lookup uses full archive paths. The restore code
strips the validated parent prefix before checking collisions, repository
overlap and destination names. It publishes each file under that same relative
path. Neither the index entries nor the configured overwrite policy change.

Restore validates relative paths before writing. It opens the output directory
and walks parents with descriptor-relative `openat` and `O_NOFOLLOW`.
Regular files are created under exclusive temporary names in the destination
directory. Restore checks the ordered block list against the blob ID. The
same bounded block reader used by fsck verifies the gzip stream, size and
CRC64 or SHA-256 ID of each block. Restore checks the total length,
applies permissions and timestamps, syncs and closes the file. Symlinks are
created under temporary names with their literal targets.
`replace` uses `renameat` to replace a file or link atomically. `skip` and
`error` use `linkat` to avoid overwriting a name created during the restore.
Failures remove the temporary name. Each publication is independent.
Ownership, ACLs, extended attributes and original directory metadata are
outside the restore format.

## Linking a file version

The [top-level and interactive `ln` commands](../cmd/ln.go) share one
selector. A full entry ID takes precedence over a numeric position, including
when the ID contains only digits. Positions use the same newest-first order
as `versions FILE`. Only the live source path's version map participates.

[`Superblock.LinkVersions`](../internal/fs/link.go) handles both single links
and batches from `ln --batch` or the MCP `link_files` tool. It resolves every
source against the same live index. An empty ID selects `Versions.Latest`.
Repeated sources are valid. A set of destinations catches duplicates and
parent conflicts. One scan of the live paths checks for occupied files and
inferred directories across the whole batch. The planner rejects tombstoned
destinations before starting a transaction.

For each link the planner copies the `RegularFile`, changes its path and
clears the source's `Current` preference. The file stats, revision and
`BlobID` stay unchanged. The writer rechecks the index under the writer
lock, detaches the entries map once and stages the destination descriptors.
It can reuse identical descriptors retained by snapshots. No stored blobs
or blocks are read or rewritten. A staging failure rolls back new objects.
One commit publishes the entire batch as a single generation, regardless
of merge checkpoint settings. Version 0 publishes the inline index.
Version 1 updates the affected entry partitions and publishes one manifest.

## Removal and reference tracking

[`RemoveTargets`](../internal/fs/remove.go) expands top-level patterns to
archive paths. `Remove` passes those paths to `RemovePaths`. Interactive removal
resolves and expands archive paths itself. It keeps separate sets of exact file
operands and recursive directory operands: `rm a` selects the file and
`rm -r a/` selects strict descendants, preserving all versions of `a`. Both
objects can also be selected together in either argument order. Top-level
removal shares restore's `matchingPaths` selection: a bare file or symlink name
selects only that entry, a trailing slash selects strict descendants, and a bare
name falls back to descendants only when no exact entry exists. Globs still
match whole paths without crossing `/`. Removal intentionally omits restore's
ancestor-conflict validation, so `rm a a/` can remove both. `Remove` inherits
these rules through `RemoveTargets`. Both command interfaces build an
exact path-to-version-ID selection and call `RemoveVersions`, so a quoted
literal `*` or `[` in a filename is not interpreted a second time.

`cmd/remove_versions.go` shares the numbered chooser between top-level and
interactive removal. Tables use the same sorting and metadata formatter as
`versions`. The selector accepts individual numbers, inclusive ranges, or all,
validates a complete answer, and deduplicates indices before mapping them to
entry IDs. All choices are collected before mutation. Blank input skips a path;
cancel, unanswered EOF, or an I/O error abandons the pending selection.
`--all-versions` bypasses the chooser; interactive `-f` also bypasses all prompts.
Top-level removal retains its final confirmation. Interactive removal rebuilds
the sorted path list, so removing the newest entry exposes the next saved version.

`RemovePaths` still removes all versions and returns a path count for callers
using the original API. `RemoveVersions` returns a removed-version count;
empty selections and missing IDs/paths are ignored, never interpreted as all.
Both delegate to the same index/garbage-collection implementation.

Reference counts live only in memory. Each regular-file version counts
once toward its blob. Each occurrence of a block in an indexed blob counts
once toward that block, including repetitions. Loading the index establishes
the counts. Other publications invalidate them, so the first removal after
a merge rebuilds them from the active index.

1. Copy just the selected paths' version groups and record which IDs were
   actually removed. A dry run stops here.
2. While checking for shared entry IDs, count surviving versions for the
   affected blobs and any previously unreferenced blobs. This accounts for
   in-memory edits since loading. When a blob reaches zero, deduct its block
   occurrences once. Include previously unreferenced indexed data in cleanup.
3. Stream the replacement index, applying these changes while serializing.
   The active maps and counts remain unchanged while the write is pending.
4. Once publication is confirmed, apply the changed groups and counts to
   the live index. Retire physical objects only after this point. A cleanup
   failure leaves the new index and its counts active.

A failed cleanup leaves a journal on local, S3 and Azure repositories. Run `recover`
before fsck to finish the pending deletions. Local storage prunes empty
physical parent directories after each deletion.

## Statistics

[`Stats`](../internal/fs/stats.go) walks all saved versions and measures four
byte totals:

| Symbol | Meaning |
| --- | --- |
| `L` | Sum of regular-file sizes across all entry versions. |
| `B` | Sum of sizes of distinct referenced blobs. |
| `U` | Sum of uncompressed sizes of distinct referenced blocks. |
| `C` | Sum of stored byte lengths of those compressed block objects. |

Whole-file savings are `L − B`; additional block-sharing savings are `B − U`;
total sharing is `L − U`; compression savings are `U − C`; overall savings are
`L − C`. Their percentages use the relevant stage's input as denominator.
The logical/stored ratio is `L / C` when `C > 0`. Negative savings are displayed
as increases. Metadata and unreferenced objects are excluded from these totals.

Usage records track occurrence count, first referring path, and a cross-file
boolean. Blob usage propagates through every block occurrence, preserving
repeated blocks and references from saved versions. A second distinct path sets
cross-file usage; multiple versions at one path alone do not. This avoids
holding a full set of referring paths for every block.

The method checks referenced metadata and size consistency, but it does not
decompress block data. Local storage uses file sizes. For multiple referenced
S3 or Azure blocks, `Stats` consumes `ListBlobSizes` pages and counts only the first
occurrence of each referenced ID. A completed listing missing a referenced
block is an error. `Stats` uses individual HEAD requests for a single
referenced block or when the provider denies or lacks listing support.
Other listing failures are reported to the caller.

## Verification, fsck, and rebuild

### Verify

`Verify` starts with a normally loaded superblock. It builds stored-ID sets for
blocks, blobs, and entries; full mode decompresses objects into `io.Discard`,
while shallow mode only enumerates them. Verification marks matches directly
in the stored-ID sets. Only missing or corrupt objects need path diagnostics.
The verifier traces affected blobs to their saved paths and expands one
diagnostic at a time, deduplicating names shared by several versions or
repeated blocks. Missing, unindexed or corrupt objects fail verification. Structured scan, reference and orphan events drive a throttled terminal display. Verification issues remain visible in quiet mode.

Full version 1 verification additionally checks SHA-256 object IDs and
descriptor structure. Version 0 relies on gzip integrity for stored objects.
Use `fsck` for physical layout checks and full metadata reconciliation. “Unreferenced” here means absent from the corresponding index
map, which is less comprehensive than checking reachability from entries.

### Logical reads

`history` loads the exact path partition once per distinct digest across the
live view and catalog. `diff` compares selected versions and can pin both
views to one manifest. Cross-format pairs hash checked file streams, caching
one digest per distinct blob. `export` streams checked PAX tar data to a
private sibling file and publishes with a no-clobber hard link. Stdout is
streamed directly. `mount` builds a read-only FUSE tree of the selected view.
Random reads skip preceding blocks using their indexed lengths and validate
each accessed block before exposing its bytes, including version 0 blocks.

### Archive comparison

`CompareArchives` compares two physical repositories independently of key
normalization and superblock loading. Either side can be a directory, packed
file, S3 or Azure location. `ArchiveWalker` exposes literal storage paths, types,
sizes, link targets, and a reader valid during each visit. Local walking does
not follow child symlinks. S3 and Azure listings retain physical keys and sizes,
including malformed or misplaced objects that normal `ListBlobs` filters out.
Both backends read those literal keys without fan-out remapping. Azure skips
the reserved empty lease blob.

Each side is scanned once. Full mode hashes regular files with SHA-256
through a bounded buffer. Shallow mode uses metadata. Both include backups,
legacy names and unindexed files. Directory records and filesystem metadata
are ignored.

[`compareIndex`](../internal/fs/compare_index.go) sorts each side by literal
path. Small inputs stay in memory. At roughly 3 MiB of metadata it writes a
sorted run to a private, immediately unlinked file in the temporary directory.
Each record uses a 49-byte header followed by the raw path and link bytes,
preserving invalid UTF-8 and newlines. One file holds all runs on that side.
The merge keeps one reader and current record per run. Equal names retain
input order, so the first member wins and each duplicate is reported.

The first traversal of the sorted metadata detects duplicates and resolves
tar hard-link chains, including forward references. Only aliases and their
targets need a separate lookup table. A second traversal merges the two
sorted streams and reports differences in path order. Neither traversal
reopens payloads. Cancellation and errors close the scratch files.

Gzip is detected by its magic bytes and read through the checksum trailer.
Plain tar retains the underlying file's seek capability so shallow checks can
skip payloads. Nonzero trailing bytes are rejected, preventing a concatenated
tar from silently hiding extra members. Unsafe paths and invalid hard links
abort checking; duplicate file paths and unsupported types prevent success.
Shallow S3 or Azure comparison lists objects and sizes. Full comparison also
downloads each object. I/O failures abort comparison rather than appearing as
missing files. The command accepts two positional locations, or the left
location via `-a`/configuration and the right as an argument. Global backend
selection applies to the left. Each side resolves S3 and Azure settings independently.
Explicit global S3 flags override both sides, and right-side flags override
only the right copy of `storage.S3Options`. Issue callbacks stream discrepancies. Optional progress
callbacks report the side, visited path counts, and processed regular-file
bytes. Both inputs must remain idle; comparison does not take a snapshot or
acquire locks. Neither input is extracted or modified.

### Fsck inspection

`CheckArchive` returns a `CheckReport` without mutating storage. It uses the
shared decoder and record checks, collecting repairable issues while checking
the remaining records. The report contains discrepancies, proposed object
counts, recovery/recreation counts, and the private repair state.

The inspection sequence is:

1. Preserve the raw index bytes if present. Decode the superblock with checked
   JSON/gzip readers, retaining usable sections even when others are invalid.
   Missing or corrupt indexes become repairable issues; an unsupported future
   format version is an error rather than a rewrite candidate.
2. Inventory physical storage. Report invalid locations, nonregular objects,
   symlinks, and empty directories through `ArchiveInspector` when available.
3. Read blocks, then blob descriptors, then entry records. Check gzip integrity,
   original-size fields, object names, required metadata, and hashes.
4. Reject blobs with absent/corrupt blocks or inconsistent total lengths.
   Reject entries with absent/unusable blobs or size mismatches.
5. Cross-reference disk objects and index sections. Disk-valid records supply
   corrected metadata. Missing entry records can be recreated from valid index
   metadata, while corrupt physical entry records are not revived this way.
6. Recover valid orphan blobs under `lost+found`, retain referenced blocks,
   identify unused blocks, and assemble the complete replacement index.

`readCheckedObject` tracks raw backend read errors separately from content
errors. Permission/device/close failures abort the scan; they do not turn an
object into a deletion candidate. Checked JSON decoding attempts a second
decode and requires EOF, forcing the gzip reader through its trailer and
rejecting trailing JSON. Block validation limits decompressed reads to one byte
beyond `BlockSize`, calculates the format's digest, and checks the filename. Blob validation
hashes the ordered block IDs and validates the declared size against available
blocks. Entry validation checks required fields, file type, a clean relative
path, size, referenced ID, and metadata hash.

Recoveries use the blob hash because an orphan blob has no surviving entry
pathname. A fresh entry hash is calculated from the new path and metadata.
Names use numeric suffixes on collision; a file or symlink occupying
`lost+found` blocks repair before mutation.

The optional progress callback receives `(phase, completed, total)`. Directory
discovery begins with total `-1`; later totals come from the stored inventory,
including corrupt and unindexed objects. Each object-validation phase starts
at zero and advances once per inspected object. In the default output mode, `-v` enables a
terminal display that updates on phase changes or about every two seconds
and formats percentages per phase. Zero-length phases are complete. Reference
reconciliation and repair do not currently have separate percentage callbacks.

### Fsck repair

`CheckReport.Repair` applies the plan after command-layer confirmation or `-y`:

1. Refuse blocked plans and dry runs. Acquire the writer lock, compare the
   original index digest and recheck the inventory against the inspected plan.
2. Stage missing recovery entries. Back up the original index to
   `superblock.json.gz.fsck.bak` if present and publish the repaired index.
3. Delete scheduled objects only after confirmed publication. Then remove
   reviewed invalid physical paths and prune empty directories. Arbitrary
   physical paths are never replayed from the journal. Repeat fsck if this
   final cleanup fails.

### Rebuild

`RebuildSuperblock` reconstructs a separate index from stored descriptors
and consults the active manifest to exclude historical data when snapshots
exist. It checks descriptor gzip streams, original
lengths, JSON fields and IDs using the same readers as `fsck`. It reads each
referenced block header once and checks the four-byte original length, block
size limits and blob and entry size totals. A validation failure leaves both
the active index and any previous rebuild output untouched.

Under the writer lock, rebuild stores the validated candidate as gzip-compressed
`rebuilt_superblock.json`. Use `fsck` for block payload hashes, orphan
recovery and storage layout repairs.

## Consistency and implementation limits

- The full superblock and fsck inventory/repair state live in memory.
  The browsers also keep a sorted path list. File reads stream blocks, but
  metadata memory usage grows with archive size.
- Coordination covers cooperating writers. Readers do not automatically pin generations.
  Keep sources idle during reads and avoid older writers and external edits.
  The history-file lock is independent. The journal supports process
  interruption recovery. It cannot compensate for storage losing durable data.
- Checksums detect accidental changes. Only encrypted archives authenticate
  stored object contents with a secret key.
- Source files can change during ingestion; metadata and block reads are not
  captured from a filesystem snapshot. Preserved modification times can
  defeat the optional metadata-only modes.
- A snapshot captures all per-path versions in a generation. “Latest” follows
  file modification time within the selected view. The `restore` command
  offers a numbered chooser for older versions. The `ln` command also
  accepts a full live version ID.
- Directory metadata, empty directories, hard-link relationships, ACLs, and
  extended attributes are not represented. Owner/group names are recorded but
  restore does not apply ownership.
- Normal key validation rejects absolute and parent-traversal keys but does
  not establish a general symlink-safe host filesystem boundary. Fsck's
  inventory and restore use explicit no-follow checks. Restored symlinks
  still contain the original target text and may point outside the tree.
- Unix-specific `Stat_t`, `flock`, and `rmdir` usage requires platform work for
  a Windows port. Generating a PowerShell completion script is not a guarantee
  that the executable builds on Windows.

## Development and testing

From the repository root:

```sh
make build
make test
make vet
```

Equivalent Go commands are:

```sh
go build -o bin/erwtensoep ./cmd
go test ./...
go vet ./...
```

To measure allocations and execution time, run the included benchmarks.

```sh
go test ./internal/fs ./cmd -run '^$' -bench . -benchmem -count=3
```

`BenchmarkVerifyShared` uses 10,000 paths referencing one 1,024-block blob.
`BenchmarkArchiveBrowser` opens an index of 50,000 paths. Other cases cover
large index reads and writes, removal previews, compression, deduplication,
tar scanning and disk-backed comparison. `BenchmarkStatsS3` reports requests
per operation against the local fixture, which returns two keys per page.
`B/op` measures cumulative bytes allocated per operation. Peak heap usage is a separate metric.

Tests use temporary directories, memory backends, and a local HTTP S3 fixture
with dummy credentials. No live provider account is required. S3 tests need
permission to bind a localhost port. The command integration
tests build temporary executables and exercise local, tar, and S3 archives through
merge, reconstruction, restoration, shell commands, statistics, deletion, and
fsck. Run focused areas with:

```sh
go test ./internal/fs -run FSCK
go test ./internal/storage
go test ./cmd -run 'Shell|History|Completion'
go test ./cmd -run Integration
go test ./internal/storage ./internal/fs ./cmd -run S3
```

Run the Azure unit tests with `go test ./internal/storage ./internal/fs ./cmd -run Azure`.
For integration tests, install Azurite in a temporary directory and point
`ERWTENSOEP_AZURITE` at its executable. Each test starts a loopback-only
emulator with its own temporary data, account and container. No cloud
credentials are required.

```sh
azdir=$(mktemp -d)
npm install --prefix "$azdir" --ignore-scripts --no-audit --no-fund azurite@3.38.0
ERWTENSOEP_AZURITE="$azdir/node_modules/.bin/azurite-blob" \
  go test -count=1 ./internal/storage ./internal/fs ./cmd -run Azure
```

| Test area | Important behaviors |
| --- | --- |
| `internal/storage/azure_test.go`, `internal/fs/azure_test.go`, `cmd/azure_test.go` | URL and request validation, config encryption, both formats, leases, conditional writes, batch cleanup, recovery, encrypted restore and S3 replication. |
| `internal/fs/snapshot_test.go`, `cmd/phase_eight_test.go` | Snapshot retention, interrupted publication, lost manifests, encrypted migration and transfers, tamper detection, read-only tar restore, local and mock S3 recovery. |
| `cmd/config_command_test.go` | Strict validation, effective defaults and overrides, alias resolution, credential redaction on both output streams and offline inspection. |
| `cmd/config_encrypt_test.go` | Credential encryption and tamper detection, safe file replacement, file and environment precedence, separate repository passwords, noninteractive failures and one unlock across two S3 buckets. |
| `internal/storage/location_test.go`, `cmd/repository_url_test.go`, `cmd/repository_alias_test.go` | Named repositories, literal `@` paths, URL parsing, legacy path selection, configuration, read-only access, comparison operands and local merge exclusions. |
| `internal/archiveformat/index_test.go`, `internal/fs/metadata_test.go`, `cmd/metadata_test.go` | Damaged indexes, unsupported versions, typed entry round trips, safe refusal, rebuild validation and recovery. |
| `internal/fs/backup_test.go`, `restore_test.go`, `rebuild_test.go` | Versions, sharing, restoration patterns, independent index reconstruction. |
| `internal/fs/merge_tar_test.go`, `internal/fs/merge_tar_single_test.go`, `cmd/merge_tar_test.go` | Both tar import modes, forward-only reads, rollback, metadata, hard links, exclusion order, size limits, dry runs, damaged/unsafe sources, fixed block boundaries, warnings, mixed sources and local/S3 round trips. |
| `internal/fs/progress_test.go`, `cmd/progress_test.go` | Event counts, quiet and JSON output, blocked S3 calls, signals, checkpoints, rollback and restore cancellation. |
| `internal/fs/transaction_test.go`, `internal/fs/s3_journal_test.go`, `cmd/recover_test.go` | Competing writers, interrupted staging, batched and legacy S3 recovery, conditional publication, lost responses and cleanup retries. |
| `internal/fs/migrate_test.go`, `cmd/migrate_test.go` | Version conversion, SHA-256 identities, query isolation, segment reuse, rollback, recovery and tar compatibility. |
| `internal/fs/merge_repo_test.go`, `cmd/merge_repo_test.go` | Version union, dry-run counts and transfer estimates, block reuse, conflicts, rollback, inode identity, source protection, tar import, S3 copy requests and cross-backend fallback. |
| `internal/storage/tar_test.go`, `readonly_test.go`, `internal/fs/readonly_test.go`, `cmd/tar_backend_test.go` | Tar offset reads, bounds, hard links, malformed/replaced inputs, modern/legacy indexes, read-only API enforcement, early command rejection, configuration overrides, and S3 reads without write requests. |
| `internal/fs/read_test.go` | Streaming across blocks, early close, missing/corrupt content. |
| `internal/fs/remove*_test.go`, `cmd/remove_versions_test.go`, `cmd/remove_collision_test.go` | Partial/all-version removal, file/directory collisions, shared data retention, exact paths, persistence, cancellation, dry run, failed index writes and prompt I/O. |
| `internal/fs/tombstone_test.go`, `cmd/tombstone_test.go`, `cmd/interactive_tombstone_test.go` | Tombstones across snapshots and merges, rule exports, confirmation, shell navigation and simulated file manager edits. |
| `internal/fs/stats_test.go`, `cmd/stats_test.go` | Sharing calculations, paginated S3 sizes and request counts, compression expansion, report formatting. |
| `internal/fs/workers_test.go`, `cmd/workers_test.go` | Bounded parallelism, deduplication, progress order, rollback, cancellation, worker settings. |
| `internal/storage/transfer_test.go` | S3 copy fallback after temporary failures, permission denial and unsupported operations. |
| `internal/storage/writer_test.go`, `internal/fs/transaction_test.go`, `cmd/recover_test.go` | S3 writer process exit, PID reuse, reboot, heartbeat conditions, outstanding requests, competing claims, read-only lock listings and legacy release. |
| `internal/fs/fsck_test.go`, `cmd/fsck_test.go` | Corruption cascades, orphan recovery, stale plans, index discrepancies, I/O failures, confirmation, progress totals/percentages, clean rechecks. |
| `internal/storage/*_test.go` | Backend contracts, fan-out layout, size fallback, pruning, no-follow inventory. |
| `internal/storage/s3_test.go`, `internal/fs/s3_test.go`, `cmd/s3_test.go` | Endpoint/region/credential configuration, signed HTTP requests, pagination, prefix isolation, errors, full S3 command flow, corruption repair, orphan recovery. |
| `cmd/cli*_test.go` | Navigation, globs/quoting, listings and saved versions, pager, completion, history persistence, removal, and same-name file/directory selection. |
| `cmd/backup_safety_test.go`, `internal/fs/restore_atomic_test.go`, `internal/fs/versions_test.go` | Partial backup exit codes, atomic publication, overwrite policies, failed reads, symlink containment, same-second and preserved-time changes, revision persistence and hard links. |
| `internal/fs/restore_collision_test.go`, `cmd/restore_collision_test.go` | Exact file versus directory restore, nested collisions, symlink ancestors, and rejection before prompts or output mutation. |
| `cmd/interactive_restore_test.go` | Shell and file manager restores, version selection, host paths, read-only snapshots, cancellations and existing files. |
| `cmd/version_selection_test.go` | Selected-version reads, size totals, restoration/listing, symlinks, skipped paths, cancellation, input/output errors, latest flags, and pager input boundaries. |
| `cmd/ln_test.go`, `internal/fs/link_test.go` | Links in both formats, live version selection, independent histories, shared data, rollback and snapshot retention. |
| `cmd/file_test.go`, `internal/fs/read_test.go`, `internal/media/media_test.go` | First-block read counts, corruption, metadata decoding, truncated input, text and JSON, snapshots and shell paths. |
| `cmd/lifecycle_test.go`, `internal/fs/lifecycle_test.go` | Repository lifecycle model, stopped writer, encrypted repair, legacy fixtures, packed archives, retention, logical export and FUSE node reads. |
| `internal/storage/capabilities_test.go` | Scoped S3 batch requests and per-object failures. |
| `cmd/integration_test.go` | Actual executable behavior and persistence across invocations. |

When adding a command, register it with Cobra and document its options and
config behavior. When adding a shell command, update dispatch, `shellHelp`,
`shellCommands` for completion, and relevant path-completion rules. A new
backend should preserve canonical key semantics and reader ownership; implement
the optional size and inspector interfaces when it can support them.

Archive-format changes need particular care: IDs, metadata serialization,
gzip extra fields, validation, reconstruction, and deletion all share format
assumptions. Update both readers and writers and exercise saved-object fixtures
and corruption tests. Keep this manual, the user manual, and built-in help in
step with observable behavior.
