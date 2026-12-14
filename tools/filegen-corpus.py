#!/usr/bin/env python3
"""Capture quiescent checkpoints from one upstream filegen history for Go tests."""
import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import tarfile
import time


def controls(root, number):
    """Guarantee block boundaries, shared data, filters and history in every seed."""
    root.mkdir(exist_ok=True)
    block = b'0123456789abcdef' * 65536
    if number == 1:
        for name, payload in [('empty', b''), ('minus-one', block[:-1]), ('exact', block),
                              ('copy', block), ('renamed', b'retain old path'),
                              ('collision', b'file before directory'), ('omit.tmp', b'filtered'),
                              ('.erwtensoep', b'omit.tmp\n.erwtensoep\n')]:
            (root / name).write_bytes(payload)
        os.link(root / 'exact', root / 'hard link')
        os.mkfifo(root / 'fifo', 0o600)
        with (root / 'sparse').open('wb') as sparse:
            sparse.seek(len(block) * 2)
            sparse.write(b'x')
    if number == 2:
        (root / 'renamed').rename(root / 'new name')
        (root / 'collision').unlink()
        (root / 'collision').mkdir()
        (root / 'collision' / 'child').write_bytes(b'child after file')
    version = root / 'versioned'
    version.write_bytes(block + bytes([number % 256]))
    version.chmod(0o750 if number % 2 else 0o640)
    link = root / 'link'
    link.unlink(missing_ok=True)
    link.symlink_to('versioned' if number % 2 else 'missing target')
    for path in [link, version]:
        # Round 2 is deliberately older by mtime than round 1.
        stamp = 1_600_000_000 + (0 if number == 2 else number)
        os.utime(path, (stamp, stamp), follow_symlinks=False)


def checkpoint(source, output, number):
    # Compute the oracle from the source, independently of the tar writer.
    records = {}
    for root, dirs, files in os.walk(source):
        for name in dirs + files:
            path = Path(root) / name
            info = path.lstat()
            rel = path.relative_to(source).as_posix()
            if rel in ('controls/.erwtensoep', 'controls/omit.tmp'):
                continue
            record = {'mtime': info.st_mtime_ns // 1_000_000_000}
            if stat.S_ISLNK(info.st_mode):
                record['target'] = os.readlink(path)
            elif stat.S_ISREG(info.st_mode):
                digest, blocks = hashlib.sha256(), []
                with path.open('rb') as f:
                    while chunk := f.read(1024 * 1024):
                        digest.update(chunk)
                        blocks.append(hashlib.sha256(chunk).hexdigest())
                record.update(mode=stat.S_IMODE(info.st_mode), size=info.st_size,
                              sha256=digest.hexdigest(), blocks=blocks)
            else:
                continue
            records[rel] = record
    stem = output / f'round-{number:04d}'
    stem.with_suffix('.json').write_text(json.dumps(records, sort_keys=True, indent=2) + '\n')

    def header(member):
        member.uid = member.gid = 0
        member.uname = member.gname = ''
        # The v0 repository keys versions at whole-second precision.
        member.mtime = (source / member.name).lstat().st_mtime_ns // 1_000_000_000
        return member

    with stem.with_suffix('.tar.gz').open('xb') as raw, gzip.GzipFile(
            filename='', fileobj=raw, mode='wb', mtime=0) as gz, tarfile.open(
            fileobj=gz, mode='w|', format=tarfile.PAX_FORMAT) as tar:
        tar.add(source, arcname='.', filter=header)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path, help='new directory for source, state, logs and checkpoints')
    parser.add_argument('--filegen', default='filegen')
    parser.add_argument('--seed', type=int, default=42)
    parser.add_argument('--rounds', type=int, default=3)
    parser.add_argument('--steps', type=int, default=80)
    parser.add_argument('--max-file-size', default='8K')
    parser.add_argument('--max-total-size', default='64K')
    args = parser.parse_args()
    if args.rounds < 1 or args.steps < 1:
        parser.error('rounds and steps must be positive')
    version = subprocess.check_output([args.filegen, '--version'], text=True).strip()
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=False)
    source = output / 'source'
    churn = source / 'churn'
    churn.mkdir(parents=True)
    os.umask(0o022)
    for i in range(1, args.rounds + 1):
        flags = ['--seed', str(args.seed)] if i == 1 else [
            '--resume', str(output / f'filegen-{args.seed}.state.yaml')]
        subprocess.run([args.filegen, 'run', *flags, '--steps', str(args.steps),
                        '--out-dir', str(output), '--max-file-size', args.max_file_size,
                        '--max-total-size', args.max_total_size, '--set', 'symlink.absolute=0',
                        str(churn)], check=True)
        controls(source / 'controls', i)
        checkpoint(source, output, i)
        if i < args.rounds:
            # Keep separate backup generations distinct even on a fast machine.
            time.sleep(1)
    # Publish this last so an interrupted generation cannot pass as a shorter run.
    run = dict(generator=version, seed=args.seed, steps=args.steps, rounds=args.rounds,
               max_file_size=args.max_file_size, max_total_size=args.max_total_size)
    (output / 'corpus.json').write_text(json.dumps(run, indent=2) + '\n')


if __name__ == '__main__':
    main()
