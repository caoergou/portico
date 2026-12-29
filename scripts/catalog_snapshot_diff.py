#!/usr/bin/env python3
"""Say what changed between two snapshots of the models.dev catalog.

Prints `changed=true` or `changed=false`, and writes a summary in Markdown for the
person who reviews the update. Names in a snapshot come from a public catalog that
anybody can edit, so they appear only inside code blocks: see clean() and render().
"""

import argparse
import collections
import datetime
from decimal import Decimal
import json
from pathlib import Path
import re
import sys

# GitHub refuses the body of an issue above 65,536 characters. The limit here counts
# bytes, which are never fewer, and leaves room for the text around the summary.
DEFAULT_LIMIT = 60_000
# The summary names this many added and removed models; prices have no such limit.
LISTED_MODELS = 150
LONGEST_NAME = 200

RATES = {"i": "input", "o": "output", "r": "cache read", "w": "cache write", "e": "explicit cache read"}
PRICE_FIELDS = ("p", "op", "nx", "k")
OTHER_FIELDS = {
    "n": "name", "c": "canonical ID", "f": "family", "d": "release date", "u": "date of the last update",
    "st": "status", "t": "tool calls", "r": "reasoning", "ro": "reasoning options", "s": "structured output",
    "m": "modalities", "l": "context or output limit",
}


def clean(text):
    """One printable line: no line break, control, invisible or direction character."""
    text = "".join(c if c.isprintable() else f"\\u{ord(c):04x}" for c in str(text))
    return text if len(text) <= LONGEST_NAME else f"{text[:LONGEST_NAME]}… ({len(text) - LONGEST_NAME} more characters)"


def load(path):
    snapshot = json.loads(path.read_bytes())
    if snapshot["schema_version"] != 1:
        raise ValueError(f"{path}: unknown schema_version")
    if not snapshot["providers"] or not all(isinstance(p["m"], dict) for p in snapshot["providers"].values()):
        raise ValueError(f"{path}: no providers with models")
    datetime.date.fromisoformat(snapshot["captured_at"])
    return snapshot


def at_date(model, day):
    """A model as the server uses it on a day: with the announced prices up to then."""
    later = model.get("nx", [])
    begun = [price for price in later if price["d"] <= day]
    if not begun:
        return model
    out = {key: value for key, value in model.items() if key not in ("p", "op", "nx")}
    out.update({key: value for key, value in begun[-1].items() if key != "d"})
    if len(begun) < len(later):
        out["nx"] = later[len(begun):]
    return out


def number(value):
    return format(Decimal(repr(value)).normalize(), "f") if type(value) in (int, float) else clean(json.dumps(value, ensure_ascii=False))


def price_facts(model, prefix=""):
    """Everything in a model that decides its price, as {label: value}."""
    facts = {}
    cost = model.get("p", {})
    for key in sorted(cost.keys() - {"t"}, key=lambda key: (list(RATES) + [key]).index(key)):
        facts[prefix + RATES.get(key, clean(key))] = number(cost[key])
    for tier in cost.get("t", []):
        for key, value in tier.items():
            if key != "a":
                facts[f"{prefix}above {number(tier['a'])} tokens, {RATES.get(key, clean(key))}"] = number(value)
    for key, value in model.get("op", {}).items():
        if key in ("input_bps", "output_bps"):
            facts[f"{prefix}off-peak {key[:-4]}"] = f"{value / 100:g}% of the peak price"
        elif key == "peak":
            hours = [f"{' '.join(w['days'])} {clock(w['start_minute_utc'])}-{clock(w['end_minute_utc'])}" for w in value]
            facts[prefix + "peak hours (UTC)"] = clean(", ".join(hours))
        elif key not in ("label", "label_zh"):  # they repeat the rest in words
            facts[f"{prefix}off-peak {clean(key)}"] = number(value)
    for later in model.get("nx", []):
        facts.update(price_facts({key: later[key] for key in ("p", "op") if key in later}, f"{prefix}from {clean(later['d'])}, "))
    if model.get("k"):
        facts["bundled price stays after a sync"] = "yes"
    return facts


def clock(minutes):
    return f"{minutes // 60:02d}:{minutes % 60:02d}"


def change(old, new):
    text = f"{old or 'none'} → {new or 'none'}"
    try:
        return f"{text} ({(Decimal(new) / Decimal(old) - 1) * 100:+.1f}%)"
    except (ArithmeticError, TypeError, ValueError):
        return text


def count(entries, unit):
    return f"{entries} {unit}{'' if entries == 1 else 's'}"


def price_changes(old, new):
    before, after = price_facts(old), price_facts(new)
    return [f"    {label}: {change(before.get(label), after.get(label))}" for label in {**before, **after} if before.get(label) != after.get(label)]


def one_line_price(model):
    return ", ".join(f"{label} {value}" for label, value in price_facts({"p": model.get("p", {})}).items()) or "no price"


Section = collections.namedtuple("Section", "title unit entries most")


def compare(old, new):
    """Returns whether the data changed, the sections of the summary and what is only counted."""
    day = new["captured_at"]
    before, after = old["providers"], new["providers"]
    changed = before.keys() != after.keys()
    prices, begun, addresses, added, removed = [], [], [], [], []
    counted = collections.Counter()
    for provider in sorted(before.keys() | after.keys()):
        name, was, now = clean(provider), before.get(provider, {"m": {}}), after.get(provider, {"m": {}})
        for model in sorted(was["m"].keys() | now["m"].keys()):
            entry = f"  {clean(model)}"
            if model not in was["m"]:
                added.append((name, [f"{entry}: {one_line_price(now['m'][model])}"]))
                continue
            if model not in now["m"]:
                removed.append((name, [entry]))
                continue
            stored, current = was["m"][model], now["m"][model]
            used = at_date(stored, day)
            if used is not stored:
                # The mark for a sync follows from the announced price that is now over.
                used, current = ({k: v for k, v in m.items() if k != "k"} for m in (used, current))
            fields = {key for key in used.keys() | current.keys() if used.get(key) != current.get(key)}
            changed = changed or bool(fields)
            lines = price_changes(used, current)
            if lines:
                prices.append((name, [entry, *lines]))
            elif fields.intersection(PRICE_FIELDS):
                counted["wording of the peak hours"] += 1
            elif used is not stored and stored.get("nx"):
                begun.append((name, [entry, *price_changes(*({k: m[k] for k in ("p", "op") if k in m} for m in (stored, current)))]))
            for field in fields.difference(PRICE_FIELDS):
                counted[OTHER_FIELDS.get(field, "another field")] += 1
        if provider in before and provider in after:
            facts = {key for key in (was.keys() | now.keys()) - {"m"} if was.get(key) != now.get(key)}
            changed = changed or bool(facts)
            if "a" in facts:
                addresses.append((name, [f"  {clean(was.get('a', 'none'))} → {clean(now.get('a', 'none'))}"]))
            if facts - {"a"}:
                counted["name or package of a provider"] += 1
    changed = changed or bool(added or removed)
    providers = [(clean(p), ["  " + count(len(after[p]["m"]), "model")]) for p in sorted(after.keys() - before.keys())]
    gone = [(clean(p), ["  " + count(len(before[p]["m"]), "model")]) for p in sorted(before.keys() - after.keys())]
    return changed, [
        Section("Changed prices", "model", prices, None),
        Section("Announced prices that are now in effect", "model", begun, None),
        Section("Changed provider addresses", "provider", addresses, None),
        Section("New providers", "provider", providers, None),
        Section("Removed providers", "provider", gone, None),
        Section("New models", "model", added, LISTED_MODELS),
        Section("Removed models", "model", removed, LISTED_MODELS),
    ], counted


NOTES = {
    "Changed prices": "Old → new, in USD per million tokens.",
    "Announced prices that are now in effect": "The snapshot on `main` already has these prices with their date, so no charge changes.",
    "Changed provider addresses": "Portico finds the price list of an account by this address.",
}


def render(old, new, sections, counted, limit=None, full_at=""):
    """The summary. With a limit, whole entries are left out from the end, and it says how many."""
    # A code block ends only at a fence at least as long as the one that opened it.
    longest = max((len(run) for s in sections for _, lines in s.entries for run in re.findall("`+", "\n".join(lines))), default=0)
    fence = "`" * max(3, longest + 1)

    def left_out(section, shown):
        return f"**Not shown here: {len(section.entries) - shown} of {count(len(section.entries), section.unit)}.** {full_at}".strip()

    def text(section, shown):
        out = [f"### {section.title}: {count(len(section.entries), section.unit)}", ""]
        if section.title in NOTES:
            out += [NOTES[section.title], ""]
        if shown:
            out.append(fence + "text")
            for i, (provider, lines) in enumerate(section.entries[:shown]):
                out += ([provider] if i == 0 or section.entries[i - 1][0] != provider else []) + lines
            out += [fence, ""]
        if shown < len(section.entries):
            out += [left_out(section, shown), ""]
        return "\n".join(out) + "\n"

    others = ", ".join(f"{name} {count}" for name, count in counted.most_common()) or "none"
    head = f"Snapshot of {old['captured_at']} compared with {new['captured_at']}.\n\n"
    tail = (
        "### What this summary leaves out\n\n"
        "It shows the values of prices and provider addresses, and the names of added and removed providers and models. "
        f"For every other field it only counts the models that changed: {others}. "
        "It does not check a price against the provider's own page.\n"
    )
    sections = [section for section in sections if section.entries]
    shown = [0] * len(sections)
    room = None if limit is None else limit - len((head + tail + "".join(text(s, 0) for s in sections)).encode())
    for i, section in enumerate(sections):
        most = len(section.entries) if limit is None or section.most is None else min(section.most, len(section.entries))
        if room is not None:
            # The most entries that fit; the size grows with their number.
            low, empty = 0, len(text(section, 0).encode())
            while low < most:
                middle = (low + most + 1) // 2
                if len(text(section, middle).encode()) - empty <= room:
                    low = middle
                else:
                    most = middle - 1
            room -= len(text(section, most).encode()) - empty
        shown[i] = most
    return head + "".join(text(s, n) for s, n in zip(sections, shown)) + tail


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("old", type=Path)
    parser.add_argument("new", type=Path)
    parser.add_argument("--summary", type=Path, help="write the summary here, cut to --limit")
    parser.add_argument("--full", type=Path, help="write the summary here with every entry")
    parser.add_argument("--limit", type=int, default=DEFAULT_LIMIT, help="bytes of --summary")
    parser.add_argument("--full-at", default="", help="a sentence in Markdown that says where the full summary is")
    args = parser.parse_args()
    try:
        old, new = load(args.old), load(args.new)
        changed, sections, counted = compare(old, new)
        texts = {args.summary: render(old, new, sections, counted, args.limit, args.full_at), args.full: render(old, new, sections, counted)}
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        sys.exit(f"catalog_snapshot_diff.py: {type(error).__name__}: {clean(error)}")
    for path, text in texts.items():
        if path:
            path.write_text(text, encoding="utf-8")
    print(f"changed={str(changed).lower()}")


if __name__ == "__main__":
    main()
