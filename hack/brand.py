#!/usr/bin/env python3
"""The brand rule: the name is written TIDED in prose. Lowercase `tided` is for what a computer
reads: the command, file names (tided.toml, tided.sock), the module path, the repository slug and
the domain tided.io. Run with --fix to rewrite, without it to check (exit 1 on a violation)."""
import re, subprocess, sys

FIX = "--fix" in sys.argv
# a bare "tided"/"Tided" not inside a code span, not part of a path, domain, file name or slug
WORD = re.compile(r"(?<![\w/.@`\-])[Tt]ided(?![\w/\-]|\.(?:io|toml|sock|md|json|py|go))")

PROTECT = re.compile(r"```.*?```|`[^`]*`|\[[^\]]*\]\([^)]*\)|<https?://[^>]*>|https?://\S+", re.S)

def fix_text(text):
    out, i = [], 0
    for m in PROTECT.finditer(text):
        out.append(WORD.sub("TIDED", text[i:m.start()]))
        seg = m.group(0)
        if seg.startswith("[") and not seg.startswith("[`"):  # link: fix the text, leave the target
            label, target = seg.split("](", 1)
            seg = WORD.sub("TIDED", label) + "](" + target
        out.append(seg); i = m.end()
    out.append(WORD.sub("TIDED", text[i:]))
    return "".join(out)

files = subprocess.run(["git", "ls-files", "*.md"], capture_output=True, text=True).stdout.split()
bad = 0
for f in files:
    text = open(f).read()
    fixed = fix_text(text)
    if fixed != text:
        for n, (a, b) in enumerate(zip(text.split("\n"), fixed.split("\n")), 1):
            if a != b:
                bad += 1
                if not FIX: print(f"{f}:{n}: {a.strip()}")
        if FIX: open(f, "w").write(fixed)
if bad and not FIX:
    print(f"brand: {bad} line(s) write the name in lowercase prose; run hack/brand.py --fix", file=sys.stderr); sys.exit(1)
print("brand: " + ("fixed %d line(s)" % bad if FIX else "clean"))
