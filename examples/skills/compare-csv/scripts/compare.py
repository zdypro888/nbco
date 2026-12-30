"""Compare two small CSV exports without disclosing cell contents."""
import argparse
import csv
import json
from collections import Counter
from pathlib import Path


def read_rows(path):
    with path.open(encoding="utf-8-sig", newline="") as stream:
        reader = csv.reader(stream, strict=True)
        header = next(reader, None)
        if not header:
            raise ValueError("缺少表头")
        rows = Counter()
        for row in reader:
            if len(row) != len(header):
                raise ValueError(f"第 {reader.line_num} 行的列数与表头不一致")
            rows[tuple(row)] += 1
        return header, rows


def compare(before, after):
    header, left = read_rows(before)
    other, right = read_rows(after)
    if header != other:
        raise ValueError("表头或列的顺序不一致")
    return {
        "before": sum(left.values()),
        "after": sum(right.values()),
        "removed": sum((left - right).values()),
        "added": sum((right - left).values()),
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path)
    parser.add_argument("after", type=Path)
    args = parser.parse_args()
    try:
        print(json.dumps(compare(args.before, args.after)))
    except (OSError, ValueError, csv.Error) as exc:
        parser.error(str(exc))
