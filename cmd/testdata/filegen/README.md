# Filegen regression tests

Run `make test-filegen` from the repository root. The same tests run under
`go test ./...`. Replay needs Go, a POSIX filesystem with hard links, symlinks
and FIFOs, and loopback sockets for the S3 fixture. The recorded inputs travel
with the suite. Replaying them requires no Rust installation or cloud account.

Each checked-in seed (7 and 42) has three checkpoints of 80 filegen operations.
The first invocation starts from an empty tree. Each subsequent invocation
resumes from filegen's saved state on the same tree. The capture tool pauses
mutation at each checkpoint, independently walks the source with Python, and
records a JSON manifest and a gzip-compressed POSIX tar. The manifest contains
regular-file lengths, SHA-256 digests of files and their 1 MiB blocks,
permission bits, modification times, and literal symlink targets. The source
has an additional `controls/` directory for cases that a short random run could
miss, including block-boundary sizes, shared blocks, a sparse file, a dangling
link, exclusions, backdated versions, and a file that becomes a directory.

The Go test invokes the built CLI. Each checkpoint is merged into the same
repository, once in a dry run, once for real, then a third time to check that an
unchanged merge adds zero versions. Both directory and gzip tar sources run against
local storage and a loopback S3 server. At
each checkpoint the suite runs full verify and check-only fsck, checks counts
of paths, versions, blobs and blocks, and restores every saved version into a
fresh destination. Source renames and deletions retain their previously saved
paths. Latest selection is by file modification time. The independent manifest
checks the complete set of restored paths, bytes, regular-file permissions and
times, and symlink targets. Physical object digests check for unintended writes.

After the last checkpoint the suite also opens a tar of the local repository,
restores its history, checks read-only enforcement, and compares it with the
directory before and after same-size block damage. Full verify and fsck must
detect the corrupt block. For both writable backends it
removes a path with shared content, restores from a rebuilt index, damages the
active index, repairs it, and checks the surviving history again.

## Capture and replay another seed

The checked-in histories use upstream filegen at commit
`625c6d55806946673d5d4bc96354f24a67a51b75`. To build that version and
generate a new workload, run the following from the erwtensoep checkout. Use
a new output directory for each capture.

```sh
work=$(mktemp -d)
git clone https://github.com/irsync-dev/irsync "$work/irsync"
git -C "$work/irsync" checkout 625c6d55806946673d5d4bc96354f24a67a51b75
(cd "$work/irsync" && cargo build --locked -p filegen)

python3 tools/filegen-corpus.py "$work/seed-135" \
  --filegen "$work/irsync/target/debug/filegen" --seed 135 --rounds 4 --steps 120 \
  --max-total-size 256K --max-file-size 32K
ERWTENSOEP_FILEGEN_CORPUS="$work/seed-135" make test-filegen
```

The size caps apply to the filegen subtree. Allow additional space for the
fixed controls, saved generations, and restore destinations. The capture
directory retains filegen's operation log, state, source, and checkpoints.
`corpus.json` records the generator version and parameters after the final
round. Keep that file and all `round-*.json` and `round-*.tar.gz` files to replay
the exact failing case. A new capture of the same seed reproduces the workload
on the same platform, but filesystem-assigned timestamps can differ.

Times in these checkpoints use whole seconds, the resolution used for version
identity in the v0 archive. The source manifest represents the documented
restore behavior: regular files, including the bytes of hard links and sparse
files, and symlinks. FIFO and empty-directory creation are part of the workload
and those paths should be absent after restore. Directory metadata, ownership,
extended attributes, inode identity and physical hole allocation are outside
the restore checks.

The workload and independent-manifest loop are based on the
[filegen guide](https://irsync.org/book/contributing/filegen),
[generator implementation](https://github.com/irsync-dev/irsync/tree/625c6d55806946673d5d4bc96354f24a67a51b75/crates/filegen),
and [irsync stress harness](https://github.com/irsync-dev/irsync/tree/625c6d55806946673d5d4bc96354f24a67a51b75/crates/irsync-stress).
