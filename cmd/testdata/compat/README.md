# Historical compatibility fixtures

These are physical repository copies created using the executable built from
commit `686fe6f`. Both contain a synthetic file `example.txt` with the bytes
`historical fixture\n`, timestamp 1700000000, mode 0644 and owner/group
`test`/`users`. The gzip tar wrapper carries regular repository files only.

* `legacy.tar.gz` uses a plaintext version 0 index.
* `encrypted.tar.gz` uses the original 64-byte key header and a version 1
  snapshot named `fixture`. Its public test password is `fixture-password`.

Keep these fixtures fixed when changing the writer. They check reading old
data independently of what the current encoder produces.
