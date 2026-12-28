#!/usr/bin/env python3
"""Generate local provider marks from an anomalyco/models.dev Git checkout.

Usage: python3 scripts/generate_catalog_marks.py /path/to/models.dev
Reads pinned Git objects. Only SVGs and the upstream license are required.
"""

import argparse
import json
import re
import subprocess
from collections import defaultdict
from pathlib import Path
from xml.etree import ElementTree as ET

REV = "ab07b625f13090b0f9c77d846d073b86796082d9"
WEB = Path(__file__).resolve().parents[1] / "web"
OUT = WEB / "public/provider-icons/catalog"
INDEX = WEB / "src/pages/vendors/catalog-marks.json"
NAMESPACE = "{http://www.w3.org/2000/svg}"
TAGS = {"g", "path", "rect", "circle", "ellipse", "line", "polygon", "polyline"}
NUM = r"[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[Ee][+-]?\d+)?"
NUM_LIST = re.compile(rf"{NUM}(?:[ ,]+{NUM})*")
LENGTHS = set("x y x1 y1 x2 y2 width height cx cy rx ry r stroke-width opacity fill-opacity stroke-opacity stroke-miterlimit".split())
ENUMS = {
    "stroke-linecap": {"butt", "round", "square"},
    "stroke-linejoin": {"miter", "round", "bevel"},
    "fill-rule": {"nonzero", "evenodd"}, "clip-rule": {"nonzero", "evenodd"},
    "shape-rendering": {"crispEdges", "geometricPrecision", "auto"},
    "preserveAspectRatio": {"none", "xMidYMid meet"},
}


class Unsupported(ValueError):
    pass


def safe_attribute(key, value):
    if key in LENGTHS:
        return bool(re.fullmatch(NUM, value))
    if key in ENUMS:
        return value in ENUMS[key]
    if key in {"points", "stroke-dasharray", "viewBox"}:
        return bool(NUM_LIST.fullmatch(value))
    if key == "d":
        return bool(re.fullmatch(r"[MmZzLlHhVvCcSsQqTtAaEe0-9., +\-]+", value))
    if key == "transform":
        return bool(re.fullmatch(r"(?:(?:matrix|translate|scale|rotate|skewX|skewY)\([0-9., Ee+\-]+\)\s*,?\s*)+", value))
    if key in {"fill", "stroke"}:
        return value in {"none", "currentColor", "white", "black"} or bool(re.fullmatch(r"#[\da-fA-F]{3,8}|rgb\(\s*\d+\s*,\s*\d+\s*,\s*\d+\s*\)", value))
    return False


def clean_node(source, root=False):
    if not isinstance(source.tag, str) or not source.tag.startswith(NAMESPACE):
        raise Unsupported("unexpected namespace")
    tag = source.tag[len(NAMESPACE):]
    if not (root and tag == "svg" or not root and tag in TAGS):
        raise Unsupported(f"unsupported element {tag}")
    node = ET.Element("symbol" if root else tag)
    if (source.text or "").strip() or (source.tail or "").strip():
        raise Unsupported("non-geometry content")
    for key, raw in source.attrib.items():
        # Source IDs never enter the sprite. All URL and fragment references are rejected.
        if key in {"id", "role", "aria-label", "version"} or root and key in {"width", "height"}:
            continue
        value = " ".join(raw.split())
        if not safe_attribute(key, value):
            raise Unsupported(f"unsupported attribute {key}")
        node.set(key, value)
    for child in source:
        if child.tag == NAMESPACE + "title" and not child.attrib and not len(child):
            continue
        node.append(clean_node(child))
    return node


def symbol(data, name):
    if len(data) > 64 * 1024:
        raise Unsupported("oversized input")
    markup = re.sub(rb"<!--.*?-->", b"", data, flags=re.DOTALL).lstrip()
    markup = re.sub(rb"^<\?xml(?:\s[^?]*)?\?>", b"", markup, count=1)
    if b"<!" in markup or b"<?" in markup:
        raise Unsupported("XML directive")
    source = ET.fromstring(data)
    out = clean_node(source, root=True)
    view = out.get("viewBox", "").replace(",", " ").split()
    if len(view) != 4 or float(view[2]) <= 0 or float(view[3]) <= 0 or not len(out):
        raise Unsupported("no usable viewport or geometry")
    out.set("id", name)
    if not out.get("fill"):
        out.set("fill", "currentColor")
    return ET.tostring(out, encoding="unicode")


def generate(checkout):
    def git(*args):
        return subprocess.check_output(["git", "-C", checkout, *args])

    paths = git("ls-tree", "-r", "--name-only", REV, "--", "providers").decode().splitlines()
    buckets = defaultdict(list)
    ids, skipped = [], []
    for path in paths:
        if path.count("/") != 2 or not path.endswith("/logo.svg"):
            continue
        match = re.fullmatch(r"providers/([a-z0-9][a-z0-9.-]*)/logo\.svg", path)
        if not match:
            skipped.append(path)
            continue
        name = match[1]
        try:
            svg = symbol(git("show", f"{REV}:{path}"), name)
        except (Unsupported, ET.ParseError) as e:
            skipped.append(f"{name} ({e})")
            continue
        buckets[name[0]].append(svg)
        ids.append(name)
    if "fireworks-ai" not in ids:
        raise ValueError("missing expected Fireworks mark")
    OUT.mkdir(parents=True, exist_ok=True)
    for old in OUT.glob("[a-z0-9].svg"):
        if old.stem not in buckets:
            old.unlink()
    for letter, symbols in buckets.items():
        (OUT / f"{letter}.svg").write_text('<svg xmlns="http://www.w3.org/2000/svg">\n' + "\n".join(symbols) + "\n</svg>\n")
    INDEX.parent.mkdir(parents=True, exist_ok=True)
    INDEX.write_text(json.dumps(ids, indent=2) + "\n", encoding="utf-8")
    (OUT / "LICENSE.txt").write_bytes(git("show", f"{REV}:LICENSE"))
    print(f"Exported {len(ids)} provider marks in {len(buckets)} sprites. Omitted {len(skipped)}:")
    print("\n".join(skipped))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkout", type=Path)
    generate(parser.parse_args().checkout)
