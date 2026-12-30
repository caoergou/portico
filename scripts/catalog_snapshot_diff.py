#!/usr/bin/env python3
"""Say what changed between two snapshots of the models.dev catalog.

Prints `changed=true` or `changed=false`. Two snapshots are the same only when they
agree in everything but the day and the digests of the run that made them. Values are
compared as the file has them: true and 1 differ, and so do 1 and 1.0, 1e2 and 100, or
null and a missing key. The order of keys and the space between them do not count.

--full writes the complete report. --summary writes the same report for the body of an
issue: cut to a size, and it says where. "-" is the standard output. Names and values
come from a public catalog that anybody can edit, so render() puts all of them in one
code block.
"""

import argparse
import datetime
from fractions import Fraction
import json
import math
from pathlib import Path
import re
import sys

# GitHub refuses the body of an issue above 65,536 characters. The limit here counts
# bytes, which are never fewer, and leaves room for the text around the summary.
DEFAULT_LIMIT = 60_000
# The summary keeps each entry whole so a listed price always shows both values.
# Prioritize changes to existing prices over additions and removals.
LISTED_MODELS = 150

OF_THE_RUN = ("captured_at", "input_sha256", "prices_sha256", "generator_sha256")
RATES = {"i": "input", "o": "output", "r": "cache read", "w": "cache write", "e": "explicit cache read"}
OFF_PEAK = {"input_bps": "input", "output_bps": "output", "label": "label", "label_zh": "label_zh"}
PRICE_FIELDS = ("p", "op", "nx", "k")
OTHER_FIELDS = {
    "n": "name", "c": "canonical ID", "f": "family", "d": "release date", "u": "date of the last update",
    "st": "status", "t": "tool calls", "r": "reasoning", "ro": "reasoning options", "s": "structured output",
    "m": "modalities", "l": "context and output limit",
}
MISSING = object()


class Number(str):
    """A number as the file has it. As a float, 0.10000000000000000001 would be 0.1."""


def unique(pairs):
    found = dict(pairs)
    if len(found) != len(pairs):
        raise ValueError("a key is there twice in one object")
    return found


def clean(text):
    """One printable line: no line break, control, invisible or direction character."""
    return "".join(c if c.isprintable() else re.sub("(....)", r"\\u\1", c.encode("utf-16-be", "surrogatepass").hex()) for c in str(text))


def identifier(text):
    """Keep literal backslashes distinct from the escapes added by clean()."""
    return clean(text.replace("\\", "\\\\"))


def refuse(name):
    raise ValueError(f"{name} is no number in JSON")


def load(path):
    try:
        snapshot = json.loads(path.read_bytes(), parse_int=Number, parse_float=Number, parse_constant=refuse, object_pairs_hook=unique)
    except ValueError as error:
        raise ValueError(f"{path}: {error}") from error
    if raw(snapshot["schema_version"]) != "1":
        raise ValueError(f"{path}: unknown schema_version")
    if not snapshot["providers"] or not all(isinstance(p["m"], dict) for p in snapshot["providers"].values()):
        raise ValueError(f"{path}: no providers with models")
    datetime.date.fromisoformat(snapshot["captured_at"])
    return snapshot


def raw(value, ascii=True):
    """The JSON of a value, with its numbers as the file has them."""
    if value is MISSING:
        return None
    if type(value) is Number:
        return str(value)
    if isinstance(value, dict):
        return "{" + ", ".join(f"{json.dumps(key, ensure_ascii=ascii)}: {raw(value[key], ascii)}" for key in sorted(value)) + "}"
    if isinstance(value, list):
        return "[" + ", ".join(raw(item, ascii) for item in value) + "]"
    return json.dumps(value, ensure_ascii=ascii)


def compact(value):
    return "none" if value is MISSING else clean(raw(value, ascii=False))


def price_facts(model, prefix=""):
    """Everything in a model that decides its price, as {label: (reading, value)}. The reading is
    a short text, None when there is none, and "" when only a change of the value is of interest."""
    facts = {}

    def add(label, value, reading=None):
        while label in facts:
            label += " (again)"
        facts[label] = reading, value

    def named(key, names):
        return names.get(key) or f"field {compact(key)}"

    cost = model.get("p") or {}
    for key in sorted(cost.keys() - {"t"}, key=lambda key: (list(RATES) + [key]).index(key)):
        add(prefix + named(key, RATES), cost[key])
    if "t" in cost:
        add(prefix + "price tiers above (tokens)", cost["t"] and [tier["a"] for tier in cost["t"]], "")
    for tier in cost.get("t") or []:
        for key, value in tier.items():
            if key != "a":
                add(f"{prefix}above {compact(tier['a'])} tokens, {named(key, RATES)}", value)
    for key, value in (model.get("op") or {}).items():
        reading = None
        if key in ("input_bps", "output_bps") and type(value) is Number:
            reading = f"{float(value) / 100:g}% of the peak price"
        elif key == "peak":
            reading = hours(value)
        add(f"{prefix}off-peak {named(key, OFF_PEAK)}" if key != "peak" else prefix + "peak hours (UTC)", value, reading)
    if "nx" in model:
        add("dates of announced prices", model["nx"] and [{key: "stated" if value and key != "d" else value for key, value in later.items()} for later in model["nx"]], "")
    for later in model.get("nx") or []:
        start = f"{prefix}from {clean(later['d'])}, "
        for label, (reading, value) in price_facts({key: later[key] for key in ("p", "op") if key in later}).items():
            add(start + label, value, reading)
        for key in later.keys() - {"d", "p", "op"}:
            add(start + named(key, {}), later[key])
    if "k" in model:
        add("bundled price stays after a sync", model["k"])
    return facts


def hours(peak):
    """A short reading of the hours, or None when they have another form."""
    try:
        return clean(", ".join(f"{' '.join(w['days'])} {clock(w['start_minute_utc'])}-{clock(w['end_minute_utc'])}" for w in peak))
    except (KeyError, TypeError, ValueError):
        return None


def clock(minutes):
    minutes = int(minutes)
    return f"{minutes // 60:02d}:{minutes % 60:02d}"


def percent(old, new):
    """The change between two numbers, from the exact values of what is written. It is rounded
    once, at the end, to one digit, and a half goes away from zero. There is none from zero."""
    if not type(old) is type(new) is Number or any(len(n) > 300 or re.search(r"[eE][+-]?\d{4}", n) for n in (old, new)):
        return ""  # no numbers, or too long to work out exactly
    old, new = Fraction(old), Fraction(new)
    if not old:
        return ""
    tenths = (new / old - 1) * 1000
    rounded = math.floor(abs(tenths) + Fraction(1, 2))
    return f" ({'-' if tenths < 0 else '+'}{rounded // 10}.{rounded % 10}%)"


def change(old, new):
    """The one place that writes "old → new", from two (reading, value) facts. Both values are
    there as JSON, whole, so no difference between them is hidden. Readings only come before that."""
    text = f"{compact(old[1])} → {compact(new[1])}{percent(old[1], new[1])}"
    if old[0] and new[0] and old[0] != new[0]:
        return f"{old[0]} → {new[0]}, in JSON: {text}"
    return text


def price_changes(old, new):
    before, after, none = price_facts(old), price_facts(new), ("none", MISSING)
    pairs = {label: (before.get(label, none), after.get(label, none)) for label in {**before, **after}}
    return [f"    {label}: {change(was, now)}" for label, (was, now) in pairs.items() if raw(was[1]) != raw(now[1])]


def differences(old, new, skip=()):
    """The keys with another value, and both values."""
    pairs = {key: (old.get(key, MISSING), new.get(key, MISSING)) for key in sorted(old.keys() | new.keys()) if key not in skip}
    return {key: pair for key, pair in pairs.items() if raw(pair[0]) != raw(pair[1])}


def as_lines(changes, names):
    return [f"    {names.get(key, clean(key))}: {change((None, old), (None, new))}" for key, (old, new) in changes.items()]


def announced(old, new, day):
    """Reports whether the new price is the one that the old snapshot announced for a date up to this day."""
    later = [price for price in old.get("nx") or [] if price["d"] <= day]
    return bool(later) and all(raw(later[-1].get(field, MISSING)) == raw(new.get(field, MISSING)) for field in ("p", "op"))


def compare(old, new):
    """The sections of the report: a title, a unit, how many the summary lists, and (group, lines) entries."""
    before, after = old["providers"], new["providers"]
    prices, begun, facts, providers, gone, came, went, others = ([] for _ in range(8))
    top = differences(old, new, (*OF_THE_RUN, "providers"))
    if top:
        facts.append(("the snapshot itself", as_lines(top, {})))
    for provider in sorted(before.keys() | after.keys()):
        name, was, now = identifier(provider), before.get(provider, {"m": {}}), after.get(provider, {"m": {}})
        about = {"n": "name", "a": "address", "p": "package"}
        if provider not in before:
            providers.append((name, [f"    models: {len(now['m'])}", *as_lines(differences({}, now, ("m",)), about)]))
        elif provider not in after:
            gone.append((name, [f"    models: {len(was['m'])}"]))
        else:
            changes = differences(was, now, ("m",))
            if changes:
                facts.append((name, as_lines(changes, about)))
        for model in sorted(was["m"].keys() | now["m"].keys()):
            entry = f"  {identifier(model)}"
            if model not in was["m"]:
                price = ", ".join(f"{label} {reading or compact(value)}" for label, (reading, value) in price_facts(now["m"][model]).items() if reading != "")
                came.append((name, [f"{entry}: {price or 'no price'}"]))
                rest = differences({}, now["m"][model], PRICE_FIELDS)
                if rest:
                    others.append((name, [entry, *as_lines(rest, OTHER_FIELDS)]))
            elif model not in now["m"]:
                went.append((name, [entry]))
            else:
                changes = differences(was["m"][model], now["m"][model])
                lines = []
                for field in PRICE_FIELDS:
                    if field in changes:
                        old_field, new_field = ({} if value is MISSING else {field: value} for value in changes[field])
                        lines += price_changes(old_field, new_field) or as_lines({field: changes[field]}, {})
                if lines:
                    # Only another heading: the lines are the same, so nothing is hidden by it.
                    kind = begun if announced(was["m"][model], now["m"][model], new["captured_at"]) else prices
                    kind.append((name, [entry, *lines]))
                rest = differences(was["m"][model], now["m"][model], PRICE_FIELDS)
                if rest:
                    others.append((name, [entry, *as_lines(rest, OTHER_FIELDS)]))
    return [
        ("Changed prices", "model", None, prices),
        ("Announced prices that are now in effect", "model", None, begun),
        ("Changed facts of providers", "provider", None, facts),
        ("New providers", "provider", None, providers),
        ("Removed providers", "provider", None, gone),
        ("New models", "model", LISTED_MODELS, came),
        ("Removed models", "model", LISTED_MODELS, went),
        ("Other fields of new and changed models", "model", 0, others),
    ]


def count(entries, unit):
    return f"{entries} {unit}{'' if entries == 1 else 's'}"


def render(old, new, sections, limit=None):
    """The report. All text from the snapshots is in its one code block, and nowhere else."""
    sections = [section for section in sections if section[3]]

    def text(room):
        """The report with the entries that fit into this many bytes of the block."""
        block, listed = [], []
        fence_length = 3
        for title, unit, most, entries in sections:
            shown, group, body = 0, None, []
            for name, lines in entries:
                lines = ([name] if name != group else []) + lines
                if limit is not None and most is not None and shown == most:
                    break
                # Both fences must be longer than any run of backticks in a listed entry.
                # Charge their growth to this entry so omitting it frees the whole cost.
                entry = "\n".join(lines)
                needed = max(fence_length, 1 + max(map(len, re.findall("`+", entry)), default=0))
                if limit is not None:
                    size = len(entry.encode()) + 1 + 2 * (needed - fence_length)
                    if size > room:
                        continue
                    room -= size
                fence_length = needed
                body += lines
                group = name
                shown += 1
            left = len(entries) - shown
            listed.append(f"- {title}: {count(len(entries), unit)}" + (f", **{left} not shown here**" if left else ""))
            block += [f"== {title}: {count(len(entries), unit)}", *body, *([f"[not shown here: {left} of {len(entries)}]"] if left else []), ""]
        code = "\n".join(block)
        fence = "`" * fence_length
        return (
            f"Snapshot of {old['captured_at']} compared with {new['captured_at']}. "
            "Prices are in USD per million tokens, old → new.\n\n"
            + "\n".join(listed)
            + (f"\n\n{fence}text\n{code}{fence}\n" if block else "\nNo differences.\n")
            + "\nOf a removed model or provider, only the name is shown. Nothing here was compared with a provider's own price page.\n"
        )

    if limit is None:
        return text(0)
    # Reserve space for the headings and omission counts after measuring them.
    room = limit
    while True:
        out = text(room)
        over = len(out.encode()) - limit
        if over <= 0:
            return out
        if room <= 0:
            raise ValueError("the limit is too small for the summary")
        room -= over


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("old", type=Path)
    parser.add_argument("new", type=Path)
    parser.add_argument("--summary", type=Path, help="write the report for an issue here, cut to --limit")
    parser.add_argument("--full", type=Path, help="write the complete report here")
    parser.add_argument("--limit", type=int, default=DEFAULT_LIMIT, help="bytes of --summary")
    args = parser.parse_args()
    try:
        old, new = load(args.old), load(args.new)
        changed = bool(differences(old, new, OF_THE_RUN))
        sections = compare(old, new)
        if changed != any(entries for *_, entries in sections):
            raise ValueError("the report does not agree with the comparison")
        texts = [(args.summary, render(old, new, sections, args.limit)), (args.full, render(old, new, sections))]
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        sys.exit(f"catalog_snapshot_diff.py: {type(error).__name__}: {clean(error)}")
    sys.stdout.reconfigure(encoding="utf-8")
    for path, text in texts:
        if path in (Path("-"), Path("/dev/stdout")):
            # Opened again, a file behind the standard output would be written from its start.
            sys.stdout.write(text)
        elif path:
            path.write_text(text, encoding="utf-8")
    print(f"changed={str(changed).lower()}")


if __name__ == "__main__":
    main()
