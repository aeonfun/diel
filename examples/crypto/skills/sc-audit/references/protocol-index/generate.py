"""Rebuild this digest from kadenzipfel/protocol-vulnerabilities-index.

Maintainer tool; sc-audit never runs it. Usage:
  git init /tmp/pvi
  git -C /tmp/pvi fetch --depth 1 https://github.com/kadenzipfel/protocol-vulnerabilities-index d1faa1a775c4fe46dc1c3324eb418bc095717f14
  git -C /tmp/pvi checkout FETCH_HEAD
  python3 -I generate.py /tmp/pvi/categories .
Keeps each category's title, finding count, severity, Detection Heuristics and
False Positives; drops the code samples, remediation and the reference tables
that name audited protocols.
"""
import os
import re
import sys

KEEP = ("Detection Heuristics", "False Positives")
DASHES = str.maketrans({chr(0x2014): "-", chr(0x2013): "-"})


def digest(path):
    text = open(path, encoding="utf-8").read().translate(DASHES)
    title = re.search(r"^# (.+)$", text, re.M).group(1).strip()
    meta = re.search(r"^> Protocol Type: .*?\| Findings: (\d+) \| Severity: (\w+)", text, re.M)
    count, sev = (meta.group(1), meta.group(2).lower()) if meta else ("?", "?")
    body = []
    for sec in re.split(r"^## ", text, flags=re.M)[1:]:
        head, _, rest = sec.partition("\n")
        if head.strip() in KEEP:
            lines = [l.rstrip() for l in rest.strip().splitlines() if l.strip() and not l.startswith("```")]
            body.append("*" + head.strip() + ":*\n" + "\n".join(lines))
    return "## %s (%s findings, %s)\n\n%s" % (title, count, sev, "\n\n".join(body))


def main(src, out):
    for ptype in sorted(os.listdir(src)):
        d = os.path.join(src, ptype)
        if not os.path.isdir(d):
            continue
        parts = [digest(os.path.join(d, n)) for n in sorted(os.listdir(d)) if n.endswith(".md")]
        header = "# %s\n\nDetection heuristics and false positives per bug category, from audit findings on %s protocols. See README.md for the source.\n\n" % (ptype, ptype)
        with open(os.path.join(out, ptype + ".md"), "w", encoding="utf-8") as f:
            f.write(header + "\n\n".join(parts) + "\n")


if __name__ == "__main__":
    main(sys.argv[1], sys.argv[2])
