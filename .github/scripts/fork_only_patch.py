#!/usr/bin/env python3
"""Print a patch of the Go lines HEAD adds relative to BOTH <base> and <upstream>.

Fork-only (harness#191). In the fork, upstream's lint budget diffs against origin/main, so an
upstream sync makes every upstream change look new. The lines that differ from both fork main and
the upstream commit HEAD contains are the ones fork commits and merge resolutions wrote; feed this
patch to golangci-lint --new-from-patch to measure only those.

Each kept line becomes a one-line hunk with a bare "+": golangci only needs the line numbers, and
carrying no source text means no source line can be misread as a patch header.

usage: fork_only_patch.py <base> <upstream>
"""
import re
import subprocess
import sys

HUNK = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")


def added_lines(rev: str) -> dict:
    out = subprocess.run(
        ["git", "-c", "diff.noprefix=false", "diff", "-U0", "--no-color", "--no-renames", "--no-ext-diff",
         "--src-prefix=a/", "--dst-prefix=b/", rev, "HEAD", "--", "*.go"],
        stdout=subprocess.PIPE, text=True, check=True).stdout  # git errors go to the job log
    found, path, line, remaining = {}, None, 0, 0
    for row in out.split("\n"):
        if remaining:  # inside a hunk: count by the header, never by what the text looks like
            if row.startswith("+"):
                found.setdefault(path, set()).add(line)
                line += 1
                remaining -= 1
            continue
        if row.startswith("+++ "):
            path = None if row == "+++ /dev/null" else row[len("+++ b/"):]
        elif (m := HUNK.match(row)) and path:
            line, remaining = int(m.group(1)), int(m.group(2) if m.group(2) is not None else 1)
    return found


def main(argv: list) -> int:
    if len(argv) != 2:
        print(__doc__.strip().splitlines()[-1], file=sys.stderr)
        return 2
    ours, theirs = added_lines(argv[0]), added_lines(argv[1])
    files = kept = 0
    for path in sorted(ours.keys() & theirs.keys()):
        lines = sorted(ours[path] & theirs[path])
        if not lines:
            continue
        files += 1
        kept += len(lines)
        print("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s" % (path, path, path, path))
        for n in lines:
            print("@@ -0,0 +%d,1 @@\n+" % n)
    print("fork_only_patch: %d line(s) in %d file(s) are fork-written" % (kept, files), file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
