#!/usr/bin/env python3
"""Fails when a relative Markdown link or #anchor in the docs points nowhere."""
import glob, os, re, sys

os.chdir(os.path.join(os.path.dirname(__file__), ".."))
skip = re.compile(r"(^testdata/|/target/|/out/|^out/)")

def anchors(path):
    """The anchors GitHub makes: of the headings, and those of <a id="…">."""
    text = open(path, encoding="utf-8").read()
    found = set(re.findall(r'<a (?:id|name)="([^"]+)"', text))
    for h in re.findall(r"^#+ (.*)$", re.sub(r"^```.*?^```", "", text, flags=re.M | re.S), re.M):
        h = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", h).strip().lower()
        slug = name = re.sub(r"[^\w -]", "", h).replace(" ", "-")
        n = 0
        while slug in found:
            n += 1
            slug = f"{name}-{n}"
        found.add(slug)
    return found

bad = []
for f in glob.glob("**/*.md", recursive=True):
    if skip.search(f):
        continue
    for link in re.findall(r"\]\(([^)\s]+)\)", open(f, encoding="utf-8").read()):
        if link.startswith(("http://", "https://", "mailto:")):
            continue
        path, _, anchor = link.partition("#")
        target = os.path.normpath(os.path.join(os.path.dirname(f), path)) if path else f
        if not os.path.exists(target):
            bad.append(f"{f}: {link}: no such file")
        elif anchor and target.endswith(".md") and anchor not in anchors(target):
            bad.append(f"{f}: {link}: no such heading")

print("\n".join(bad) or "doc links ok")
sys.exit(1 if bad else 0)
