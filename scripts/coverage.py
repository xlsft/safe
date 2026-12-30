"""Check a combined Go cover profile across all test binaries."""

import sys
from collections import defaultdict
from pathlib import Path


def check(profile):
    # A block may occur once per test binary with -coverpkg=./...
    blocks = {}
    with profile.open() as lines:
        if not next(lines).startswith("mode: "):
            raise ValueError("invalid Go coverage profile")
        for line in lines:
            location, size, hits = line.split()
            count, covered = blocks.get(location, (int(size), False))
            if count != int(size):
                raise ValueError(f"inconsistent block size at {location}")
            blocks[location] = count, covered or int(hits) > 0

    totals = defaultdict(lambda: [0, 0])
    for location, (count, covered) in blocks.items():
        package = location.rsplit("/", 1)[0]
        for name in ("total", package):
            totals[name][0] += count if covered else 0
            totals[name][1] += count

    print("| Package | Covered | Statements | Minimum |")
    print("| :--- | ---: | ---: | ---: |")
    passed = True
    internal = False
    for name, (hit, size) in sorted(totals.items()):
        if not size:
            continue
        short = name.removeprefix("github.com/xlsft/safe/")
        internal |= short.startswith("internal/")
        minimum = 85 if name == "total" else 95 if short.startswith("internal/") else 0
        passed &= hit * 100 >= size * minimum
        limit = f"{minimum}%" if minimum else "—"
        print(f"| {short} | {100 * hit / size:.2f}% | {hit}/{size} | {limit} |")
    if not internal or not passed:
        sys.exit("Incomplete profile or coverage below threshold")


if __name__ == "__main__":
    check(Path(sys.argv[1]))
