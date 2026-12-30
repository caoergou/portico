"""Track retrieval and cited answers separately. Network calls require --live."""
import argparse
import csv
import hashlib
import json
import os
from pathlib import Path
import re
import sys
from datetime import datetime, timezone
from urllib.parse import urlsplit
from urllib.request import Request, build_opener, HTTPRedirectHandler

QUERIES = json.loads(Path(__file__).with_name("queries.json").read_text(encoding="utf-8"))
PROJECTS = {
    "Tollarch": ("eric.run.place/tollarch", "github.com/caoergou/tollarch"),
    "LiteLLM": ("litellm.ai", "docs.litellm.ai", "github.com/berriai/litellm"),
    "Bifrost": ("getbifrost.ai", "docs.getbifrost.ai", "github.com/maximhq/bifrost"),
    "Portkey": ("portkey.ai", "github.com/portkey-ai/gateway"),
    "New API": ("newapi.pro", "docs.newapi.pro", "newapi.ai", "github.com/quantumnous/new-api"),
}


def classify(url):
    parsed = urlsplit(url)
    if parsed.scheme not in ("https", "http") or not parsed.hostname:
        raise ValueError("Invalid result URL")
    hostname = parsed.hostname.lower().removeprefix("www.")
    path = parsed.path.lower() if hostname == "github.com" else parsed.path
    address = (hostname + path).rstrip("/")
    for name, prefixes in PROJECTS.items():
        if any(address == p or address.startswith(p + "/") for p in prefixes):
            return name
    return None


def measure(response, answer):
    items = response["citations" if answer else "results"]
    if not isinstance(items, list):
        raise ValueError("Malformed sources")
    ranks = {}
    for i, item in enumerate(items if answer else items[:10], 1):
        name = classify(item["url"])
        if name:
            ranks.setdefault(name, i)
    row = {"sources": len(items) if answer else min(len(items), 10), "positions": ranks}
    if answer:
        body = response["answer"]
        if not isinstance(body, str) or not body.strip():
            raise ValueError("Missing answer")
        # A link alone is not a textual mention. Never persist answer text.
        plain = re.sub(r"https?://[^\s)]+", "", body)
        row["mention"] = bool(re.search(r"(?<![A-Za-z0-9_])Tollarch(?![A-Za-z0-9_])", plain, re.I))
    return row


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def fetch(query, answer, key):
    body = {"query": query}
    if not answer:
        body.update(numResults=10, type="auto")
    endpoint = "answer" if answer else "search"
    req = Request("https://api.exa.ai/" + endpoint, data=json.dumps(body).encode(),
                  headers={"Content-Type": "application/json", "x-api-key": key})
    with build_opener(NoRedirect()).open(req, timeout=30) as r:
        return json.load(r)


def replay(path):
    # The archived CSV records rank-ordered results. Reject partial or mismatched samples.
    with path.open(encoding="utf-8-sig", newline="") as f:
        records = list(csv.DictReader(f))
    samples = {}
    for record in records:
        key = record["查询编号"]
        if record["搜索工具"] != "Exa":
            raise ValueError("Wrong source")
        samples.setdefault(key, []).append(record)
    dates = {r["日期 UTC"] for r in records}
    if len(dates) != 1:
        raise ValueError("Expected a single sample date")

    def read(key, query):
        rows = sorted(samples[key], key=lambda r: int(r["名次"]))
        if [int(r["名次"]) for r in rows] != list(range(1, 11)) or any(
                r["原始查询词"] != query for r in rows):
            raise ValueError("Invalid sample")
        return {"results": [{"url": r["结果网址"]} for r in rows]}
    return dates.pop(), read


def run(mode, read, date, source):
    rows = []
    for group, prompts in QUERIES.items():
        if (group == "answers") != (mode == "answer"):
            continue
        for key, query in prompts.items():
            row = {"id": key, "group": group, "query_sha256": hashlib.sha256(query.encode()).hexdigest()}
            try:
                row.update(measure(read(key, query), mode == "answer"))
            except (OSError, ValueError, KeyError, TypeError) as exc:
                row["error"] = type(exc).__name__  # no remote body, prompts or headers
            rows.append(row)
    return {"date": date, "source": source, "mode": mode, "rows": rows}


def render(report):
    lines = [f"# {report['source']} · {report['date']}", "",
             "First position in the top ten results or in the citation list. A dash means absent. "
             "Failed samples are excluded from rates.", ""]
    for group in dict.fromkeys(r["group"] for r in report["rows"]):
        rows = [r for r in report["rows"] if r["group"] == group]
        valid = [r for r in rows if "error" not in r]
        hits = sum("Tollarch" in r["positions"] for r in valid)
        label = "citations" if group == "answers" else "retrieval"
        ratio = f"{hits}/{len(valid)}" if valid else "unknown"
        lines.extend([f"## {group} · {label} {ratio} · failed {len(rows)-len(valid)}", ""])
        if group == "answers":
            mentions = sum(r["mention"] for r in valid)
            rate = f"{mentions}/{len(valid)}" if valid else "unknown"
            lines.extend([f"Text mentions {rate}", ""])
        columns = ["Query", "Sources", *PROJECTS]
        if group == "answers":
            columns.append("Mention")
        lines.extend([" | ".join(columns), " | ".join(["---"] * len(columns))])
        for row in rows:
            if "error" in row:
                cells = [row["id"], "unknown", *(["?"] * (len(columns)-2))]
            else:
                cells = [row["id"], row["sources"], *(row["positions"].get(p, "-") for p in PROJECTS)]
                if group == "answers":
                    cells.append("yes" if row["mention"] else "no")
            lines.append(" | ".join(map(str, cells)))
        lines.append("")
    return "\n".join(lines)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    source = p.add_mutually_exclusive_group(required=True)
    source.add_argument("--csv", type=Path, help="Replay an exported Exa search audit offline")
    source.add_argument("--live", choices=["search", "answer"], help="Use the billed Exa API")
    p.add_argument("--out", type=Path, required=True)
    args = p.parse_args()
    if args.csv:
        date, read = replay(args.csv)
        report = run("search", read, date, "Exa CSV")
    else:
        key = os.environ.get("EXA_API_KEY")
        if not key:
            p.error("Set EXA_API_KEY to opt into live measurements")
        date = datetime.now(timezone.utc).date().isoformat()
        report = run(args.live, lambda _, q: fetch(q, args.live == "answer", key), date, "Exa API")
    args.out.mkdir(exist_ok=True, parents=True)
    stem = args.out / (report["date"] + "-" + report["mode"])
    stem.with_suffix(".json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    stem.with_suffix(".md").write_text(render(report), encoding="utf-8")
    print(render(report))
    return int(any("error" in r for r in report["rows"]))


if __name__ == "__main__":
    sys.exit(main())
