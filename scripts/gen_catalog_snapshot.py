#!/usr/bin/env python3

import argparse
import datetime
import hashlib
import itertools
import json
import math
from pathlib import Path
import re
import sys
import urllib.request


DEFAULT_SOURCE_URL = "https://models.dev/api.json"
# The second output of models.dev also has the conditions of a price: hours, dates,
# regions and service tiers. It has no provider addresses, so both outputs are read.
DEFAULT_PRICES_URL = "https://models.dev/experimental/v2.0/api.json"
MAX_INPUT_BYTES = 32 * 1024 * 1024
# internal/catalog/free.go states the rule and applies it to a synced catalog.
FREE_MODELS = json.loads((Path(__file__).resolve().parents[1] / "internal/catalog/free_models.json").read_text())
UNDECLARED_ZERO = "a zero that is not declared as free"
COST_RATE_FIELDS = {"input": "i", "output": "o", "cache_read": "r", "cache_write": "w"}
# The scalar fields of snapshotModel in internal/catalog/cards.go.
MODEL_FIELDS = {
    "name": ("n", str),
    "canonical_model_id": ("c", str),
    "family": ("f", str),
    "release_date": ("d", str),
    "last_updated": ("u", str),
    "tool_call": ("t", bool),
    "reasoning": ("r", bool),
    "structured_output": ("s", bool),
}


def load_feed(data):
    # Python accepts non-JSON constants and converts e.g. 1e999 to infinity.
    # Check even discarded fields, but keep exact JSON integers as integers.
    def finite(token):
        value = float(token)
        if not math.isfinite(value):
            raise ValueError("non-finite number in models.dev input")
        return value

    def integer(token):
        finite(token)
        return int(token)

    return json.loads(data, parse_constant=finite, parse_float=finite, parse_int=integer)


def valid_int(value):
    # The snapshot uses Go int (64-bit release targets) and int64.
    return type(value) is int and -(1 << 63) <= value < 1 << 63


def valid_rate(value):
    return type(value) in (int, float) and abs(value) <= sys.float_info.max


def valid_media(value):
    return isinstance(value, list) and all(isinstance(item, str) for item in value)


def selected_fields(source, names, valid, where):
    selected = {}
    for name, key in names.items():
        value = source.get(name)
        if value is None:
            continue
        if not valid(value):
            raise ValueError(f"{where}{name}")
        if value != "" and value != []:
            selected[key] = value
    return selected


def positive_int(value):
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value if value > 0 else None
    if isinstance(value, float) and value.is_integer() and value > 0:
        return int(value)
    return None


def declared_free(provider_id, model_id):
    if re.search(r"(^|[^a-z])free($|[^a-z])", model_id.lower()):
        return True
    listed = FREE_MODELS.get(provider_id)
    return listed is not None and model_id in listed.get("models", [model_id])


def trim_reasoning_options(raw_options, error):
    if not isinstance(raw_options, list):
        return []
    out = []
    for item in raw_options:
        if not isinstance(item, dict):
            continue
        kind = str(item.get("type") or "").strip().lower()
        if not kind:
            continue
        trimmed = {"t": kind}
        values = item.get("values")
        if isinstance(values, list):
            clean_values = [str(v).strip() for v in values if isinstance(v, str) and v.strip()]
            if clean_values:
                trimmed["v"] = clean_values
        for bound in ("min", "max"):
            raw_bound = item.get(bound)
            if isinstance(raw_bound, int) and not isinstance(raw_bound, bool):
                if not valid_int(raw_bound):
                    raise ValueError(f"{error}reasoning_options.{bound}")
                trimmed[bound] = raw_bound
        out.append(trimmed)
    return out


def trim_cost_tiers(cost, error):
    by_threshold = {}
    raw_tiers = cost.get("tiers")
    if isinstance(raw_tiers, list):
        for entry in raw_tiers:
            if not isinstance(entry, dict):
                continue
            tier_meta = entry.get("tier")
            if not isinstance(tier_meta, dict) or str(tier_meta.get("type") or "").strip().lower() != "context":
                continue
            threshold = positive_int(tier_meta.get("size"))
            if threshold is None:
                continue
            if not valid_int(threshold):
                raise ValueError(f"{error}cost.tiers.size")
            rates = selected_fields(entry, COST_RATE_FIELDS, valid_rate, error + "cost.tiers.")
            if rates:
                by_threshold[threshold] = {"a": threshold, **rates}
    if by_threshold:
        return [by_threshold[k] for k in sorted(by_threshold)]

    over_200k = cost.get("context_over_200k")
    if isinstance(over_200k, dict):
        rates = selected_fields(over_200k, COST_RATE_FIELDS, valid_rate, error + "cost.context_over_200k.")
        if rates:
            return [{"a": 200000, **rates}]
    return []


# --- Prices from the second output ------------------------------------------
#
# Tollarch stores the price of a standard request: no batch, the standard service
# tier, the provider's global endpoint. A condition that this script does not know
# gives the model no price and a warning, never a guess.

# Providers that the second output lists under another name.
PRICE_PROVIDERS = {"google-vertex-anthropic": "google-vertex", "azure-cognitive-services": "azure"}
# Only models of these types are priced by text tokens alone and are added when
# the first output does not list them.
ADDED_TYPES = {"chat": "text", "embedding": "text", "reranking": "text", "decision": "text"}
# These answer without billed output tokens, so an output price of zero is a price.
NO_OUTPUT_TYPES = {"embedding", "reranking", "decision", "extraction"}
# Second names that a provider documents and neither output lists.
SECOND_NAMES = {
    # https://help.aliyun.com/zh/model-studio/qwen3-8-max, for every region
    provider_id: {"qwen3.8-max-2026-09-02": "qwen3.8-max-0902"}
    for provider_id in ("alibaba", "alibaba-cn")
}
DAYS = ("mon", "tue", "wed", "thu", "fri", "sat", "sun")
STANDARD = {"region": "global", "service_tier": "standard", "batch": False}


class NoPrice(Exception):
    """The price of a standard request cannot be stated with certainty."""


def conditions(rules):
    """Yields every (key, operators) pair in a list of conditions."""
    for when in rules:
        for key, value in when.items():
            if key == "not":
                yield from conditions([value])
            elif key in ("any", "all"):
                yield from conditions(value)
            else:
                yield key, value


def negate(result):
    return None if result is None else not result


def every(results):
    results = list(results)
    if False in results:
        return False
    return None if None in results else True


def holds(when, at):
    """Reports whether a condition holds at one point, or None when unknown."""
    results = []
    for key, value in when.items():
        if key == "not":
            results.append(negate(holds(value, at)))
        elif key == "all":
            results.append(every(holds(item, at) for item in value))
        elif key == "any":
            results.append(negate(every(negate(holds(item, at)) for item in value)))
        elif key not in at or not isinstance(value, dict) or not value:
            results.append(None)
        else:
            results.append(every(compare(op, at[key], want) for op, want in value.items()))
    return every(results)


def compare(op, have, want):
    if op == "equals":
        return have == want
    if op == "in":
        return have in want
    if op not in ("gt", "gte", "lt", "lte") or type(have) is str and type(want) is not str:
        return None
    return {"gt": have > want, "gte": have >= want, "lt": have < want, "lte": have <= want}[op]


def merge(base, override):
    """Applies an override field by field; `when` is not a field."""
    out = dict(base)
    for key, value in override.items():
        if key != "when":
            out[key] = merge(out[key], value) if isinstance(value, dict) and isinstance(out.get(key), dict) else value
    return out


def factor_at(factor, path):
    """A number scales every price below it. A path without a factor keeps its price."""
    for key in path:
        if not isinstance(factor, dict):
            break
        if key not in factor:
            return 1
        factor = factor[key]
    if isinstance(factor, dict):
        raise NoPrice("a factor for a part of one price")
    return factor


def first_write(write):
    """One price per lifetime of the cache: the provider's default comes first."""
    return next(iter(write.values()), None) if isinstance(write, dict) else write


def price_at(cost, at):
    """The rates of a standard text request at one point in time and context size."""
    parts = {}
    for side in ("input", "output"):
        part = cost["text"][side]
        for override in part.get("overrides", []):
            applies = holds(override["when"], at)
            if applies is None:
                raise NoPrice(f"condition {json.dumps(override['when'], sort_keys=True)}")
            if applies:
                part = merge(part, override)
        parts[side] = part
    cache = parts["input"].get("cache", {})
    explicit = cache.get("explicit", {})
    write_path = ("cache", "write") if first_write(cache.get("write")) is not None else ("cache", "explicit", "write")
    prices = {
        "i": (("text", "input", "price"), parts["input"].get("price")),
        "o": (("text", "output", "price"), parts["output"].get("price")),
        "r": (("text", "input", "cache", "read"), cache.get("read")),
        "w": (("text", "input", *write_path), first_write(cache.get("write")) if write_path[1] == "write" else first_write(explicit.get("write"))),
        "e": (("text", "input", "cache", "explicit", "read"), explicit.get("read")),
    }
    rates = {name: price for name, (_, price) in prices.items() if price is not None}
    if not all(valid_rate(rate) for rate in rates.values()):
        raise ValueError("invalid price in text rates")
    for rule in cost.get("multipliers", []):
        factors = {name: factor_at(rule["factor"], prices[name][0]) for name in rates}
        if not all(valid_rate(factor) for factor in factors.values()):
            raise ValueError("invalid price multiplier")
        if all(factor == 1 for factor in factors.values()):
            continue  # for images or audio
        applies = holds(rule["when"], at)
        if applies is None:
            raise NoPrice(f"condition {json.dumps(rule['when'], sort_keys=True)}")
        if applies:
            rates = {name: rate * factors[name] for name, rate in rates.items()}
    return {name: round(rate, 10) for name, rate in rates.items()}


def check_standard_price(provider_id, model_id, model, cost):
    text = cost.get("text") or {}
    if not isinstance(text.get("input"), dict) or not isinstance(text.get("output"), dict):
        raise NoPrice("no price for text input and output")
    if any(text[side].get("unit", "token") != "token" for side in ("input", "output")):
        raise NoPrice("text is not priced by token")
    paid, answered = text["input"].get("price"), text["output"].get("price")
    if paid is None or answered is None:
        raise NoPrice("no price for text input and output")
    if not valid_rate(paid) or not valid_rate(answered):
        raise ValueError("invalid price")
    if paid == 0:
        media = any(cost.get(kind) for kind in ("image", "audio", "video"))
        if answered != 0 or media or not declared_free(provider_id, model_id):
            raise NoPrice(UNDECLARED_ZERO)
    elif answered == 0 and model.get("type") not in NO_OUTPUT_TYPES:
        raise NoPrice("a zero output price that is not declared as free")


def clock_minutes(text):
    hours, minutes = text.split(":")
    return int(hours) * 60 + int(minutes)


def next_day(day):
    return (datetime.date.fromisoformat(day) + datetime.timedelta(days=1)).isoformat()


def context_tiers(cost, at, sizes):
    """The base rates and those above each context size, without repeated ones."""
    base = price_at(cost, {**at, "context": 1})
    tiers = []
    for size in sizes:
        rates = price_at(cost, {**at, "context": size + 1})
        if rates != (tiers[-1][1] if tiers else base):
            tiers.append((size, rates))
    return base, tiers


def discount(peak, low):
    """The input and output factors from one price to another, in basis points."""
    pairs = [(peak[0], low[0])] + [(a[1], b[1]) for a, b in zip(peak[1], low[1])]
    if [tier[0] for tier in peak[1]] != [tier[0] for tier in low[1]] or any(a.keys() != b.keys() for a, b in pairs):
        raise NoPrice("hours that change more than the amounts")
    out = []
    for names in ("irwe", "o"):
        factors = {round(b[n] / a[n] * 10000, 4) for a, b in pairs for n in names if n in a and a[n] != 0}
        if len(factors) != 1:
            raise NoPrice("hours with more than one factor")
        factor = factors.pop()
        if factor != int(factor) or not 0 < factor <= 10000:
            raise NoPrice("hours with a factor that is no discount")
        out.append(int(factor))
    return out


def day_label(days, names, joiner):
    days = [DAYS.index(day) for day in days]
    if len(days) > 2 and days == list(range(days[0], days[-1] + 1)):
        return names[days[0]] + joiner + names[days[-1]]
    return ", ".join(names[day] for day in days)


def schedule_labels(schedule):
    def hours(window, shift=0):
        return "–".join(f"{(window[k] + shift) // 60:02d}:{window[k] % 60:02d}" for k in ("start_minute_utc", "end_minute_utc"))

    bps, windows = schedule["input_bps"], schedule["peak"]
    days = windows[0]["days"]
    if any(window["days"] != days for window in windows):
        raise NoPrice("peak hours that differ between days")
    english = ("Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday")
    chinese = ("周一", "周二", "周三", "周四", "周五", "周六", "周日")
    every_day = len(days) == 7
    # Hours in Beijing are the same calendar day only until 16:00 UTC.
    beijing = max(window["end_minute_utc"] for window in windows) <= 16 * 60
    en = f"Peak price {' and '.join(hours(w) for w in windows)} UTC"
    en += ", every day" if every_day else ", " + day_label(days, english, " to ")
    en += f"; {100 - bps / 100:g}% off at other times"
    zh = "高峰价时段：" + ("每天" if every_day else day_label(days, chinese, "至").replace(", ", "、"))
    zh += " " + "、".join(hours(w, 480 if beijing else 0) for w in windows)
    zh += f"（{'北京时间' if beijing else 'UTC'}），其余时间 {bps / 1000:g} 折"
    if schedule.get("holidays"):
        en += " and on public holidays in China"
        zh += "，中国法定节假日全天同样 " + f"{bps / 1000:g} 折"
    return {"label": en, "label_zh": zh}


def price_with_hours(cost, day, sizes, found):
    """The price from one date on: the highest one, and when a discount applies."""
    fixed = {**STANDARD, "date": day}
    minutes = sorted({0} | {clock_minutes(want) for key, value in found if key == "utc_hours" for want in value.values()})
    by_price = {}
    for name, minute, holiday in itertools.product(DAYS, minutes, ("", "CN")):
        at = {**fixed, "utc_days": name, "utc_hours": f"{minute // 60:02d}:{minute % 60:02d}", "holiday": holiday}
        by_price.setdefault(json.dumps(context_tiers(cost, at, sizes)), []).append((name, minute, holiday))
    prices = sorted((json.loads(key) for key in by_price), key=lambda price: (price[0]["i"], price[0]["o"]))
    peak = prices[-1]
    out = {"p": dict(peak[0])}
    if peak[1]:
        # The explicit cache read follows the input price of a tier.
        out["p"]["t"] = [{"a": size, **{name: rate for name, rate in rates.items() if name != "e"}} for size, rates in peak[1]]
    if len(prices) == 1:
        return out
    if len(prices) > 2:
        raise NoPrice("more than two prices in one week")
    schedule = dict(zip(("input_bps", "output_bps"), discount(peak, prices[0])))
    times = set(by_price[json.dumps(peak)])
    workday = {(name, minute) for name, minute, holiday in times if not holiday}
    holiday = {(name, minute) for name, minute, holiday in times if holiday}
    if holiday and holiday != workday:
        raise NoPrice("other hours on a public holiday")
    if not holiday:
        schedule["holidays"] = "CN"
    if not workday:
        raise NoPrice("a higher price on public holidays only")
    windows = {}
    for name in DAYS:
        for minute, end in zip(minutes, minutes[1:] + [1440]):
            if (name, minute) in workday:
                spans = windows.setdefault(name, [])
                if spans and spans[-1][1] == minute:
                    spans[-1][1] = end
                else:
                    spans.append([minute, end])
    by_span = {}
    for name, spans in windows.items():
        for start, end in spans:
            by_span.setdefault((start, end), []).append(name)
    schedule["peak"] = [{"days": days, "start_minute_utc": start, "end_minute_utc": end} for (start, end), days in sorted(by_span.items())]
    out["op"] = {**schedule, **schedule_labels(schedule)}
    return out


def standard_price(provider_id, model_id, model, captured_at):
    """The price of a standard request from captured_at on, with later changes."""
    cost = model.get("cost") or {}
    check_standard_price(provider_id, model_id, model, cost)
    rules = [rule["when"] for side in ("input", "output") for rule in cost["text"][side].get("overrides", [])]
    rules += [rule["when"] for rule in cost.get("multipliers", [])]
    found = list(conditions(rules))
    # "At least N" and "more than N" both start the tier at N, as in the first output.
    sizes = set()
    dates = set()
    for key, value in found:
        for op, want in value.items():
            if key == "context":
                sizes.add(want)
            elif key == "date":
                wants = want if isinstance(want, list) else [want]
                dates.update(wants if op in ("lt", "gte") else [next_day(day) for day in wants] + (wants if op in ("equals", "in") else []))
    out = None
    for day in [captured_at] + sorted(day for day in dates if day > captured_at):
        price = price_with_hours(cost, day, sorted(sizes), found)
        if out is None:
            out = current = price
        elif price != current:
            out.setdefault("nx", []).append({"d": day, **price})
            current = price
    # Check derived numbers only after resolving all dates. A later
    # condition can leave the model unpriced, discarding the whole schedule.
    for entry in (out, *out.get("nx", [])):
        price = entry["p"]
        tiers = price.get("t", [])
        if any(not valid_int(tier["a"]) for tier in tiers):
            raise ValueError("invalid context threshold")
        # allow_nan=False catches floats, but Python integers can grow past
        # the Go reader's float64 range without becoming infinity.
        for rates in (price, *tiers):
            if any(type(rate) is int and not valid_rate(rate) for rate in rates.values()):
                raise ValueError("invalid price after multiplication")
    return out


def first_output_shape(model):
    """The facts of a model that only the second output lists, as in the first one."""
    abilities = model.get("capabilities") or {}
    reasoning = abilities.get("reasoning") or {}
    options = []
    if reasoning.get("supported"):
        if reasoning.get("toggle"):
            options.append({"type": "toggle"})
        if reasoning.get("effort"):
            options.append({"type": "effort", "values": reasoning["effort"]})
        if reasoning.get("budget"):
            options.append({"type": "budget_tokens", **reasoning["budget"]})

    def media(kinds):
        if not valid_media(kinds):
            raise ValueError("invalid price feed modalities")
        names = ["pdf" if kind == "application/pdf" else ADDED_TYPES.get(kind, kind.split("/")[0]) for kind in kinds]
        return list(dict.fromkeys(names))

    out = {key: model.get(key) for key in ("name", "family", "release_date", "last_updated", "status", "limit")}
    return {
        **out,
        "canonical_model_id": model.get("canonical_id"),
        "tool_call": (abilities.get("tools") or {}).get("supported"),
        "reasoning": reasoning.get("supported"),
        "reasoning_options": options,
        "structured_output": abilities.get("structured_output"),
        "modalities": {side: media(kinds) for side, kinds in (model.get("modalities") or {}).items()},
    }


def apply_prices(providers, raw, captured_at):
    """Replaces the prices of the trimmed catalog and adds the models it lacks.

    A model whose price the first output does not state is marked `k`: a running
    instance that reads the first output keeps the bundled price for it.
    """
    warnings = []
    for provider_id, provider in providers.items():
        models = provider["m"]
        listed = (raw.get(PRICE_PROVIDERS.get(provider_id, provider_id)) or {}).get("models") or {}
        for model_id, model in listed.items():
            added = model_id not in models
            if added and (provider_id in PRICE_PROVIDERS or model.get("type") not in ADDED_TYPES):
                continue
            try:
                price = standard_price(provider_id, model_id, model, captured_at)
            except NoPrice as reason:
                if added and str(reason) != UNDECLARED_ZERO:
                    continue
                if added or "p" in models[model_id]:
                    warnings.append(f"{provider_id}/{model_id}: no price, {reason}")
                if added:
                    continue
                price = {}
            except ValueError as error:
                raise ValueError(f"model {provider_id}/{model_id} has {error}") from error
            entry = trim_model(provider_id, model_id, first_output_shape(model)) if added else models[model_id]
            before = entry.pop("p", {})
            entry.update(price)
            if price.get("p", {}) != before or price.keys() - {"p"}:
                entry["k"] = True
            models[model_id] = entry
    return warnings


def add_second_names(providers):
    for provider_id, names in SECOND_NAMES.items():
        models = providers.get(provider_id, {"m": {}})["m"]
        for name, model_id in names.items():
            if model_id in models and name not in models:
                models[name] = {**models[model_id], "k": True}


def drop_undeclared_zeros(providers):
    warnings = []
    for provider_id, provider in providers.items():
        for model_id, model in provider["m"].items():
            price = model.get("p", {})
            if price.get("i") == 0 and price.get("o") == 0 and not declared_free(provider_id, model_id):
                del model["p"]
                warnings.append(f"{provider_id}/{model_id}: no price, {UNDECLARED_ZERO}")
    return warnings


def trim_model(provider_id, model_id, model):
    if not isinstance(model, dict):
        raise ValueError(f"model {provider_id}/{model_id} must be an object")
    trimmed = {}
    for field, (key, expected) in MODEL_FIELDS.items():
        value = model.get(field)
        if value is None:
            continue
        if not isinstance(value, expected):
            raise ValueError(f"model {provider_id}/{model_id} has invalid {field}")
        if value != "":
            trimmed[key] = value
    raw_status = model.get("status")
    if isinstance(raw_status, str) and raw_status.strip():
        trimmed["st"] = raw_status.strip().lower()
    error = f"model {provider_id}/{model_id} has invalid "
    reasoning_options = trim_reasoning_options(model.get("reasoning_options"), error)
    if reasoning_options:
        trimmed["ro"] = reasoning_options
    for group, output_group, names, valid in (
        ("cost", "p", COST_RATE_FIELDS, valid_rate),
        ("limit", "l", {"context": "c", "output": "o"}, valid_int),
        ("modalities", "m", {"input": "i", "output": "o"}, valid_media),
    ):
        values = model.get(group)
        if values is not None:
            if not isinstance(values, dict):
                raise ValueError(f"model {provider_id}/{model_id} has invalid {group}")
            selected = selected_fields(values, names, valid, error + group + ".")
            if group == "cost":
                tiers = trim_cost_tiers(values, error)
                if tiers:
                    selected["t"] = tiers
            if selected:
                trimmed[output_group] = selected
    return trimmed


def trim_catalog(raw):
    if not isinstance(raw, dict) or not raw:
        raise ValueError("models.dev input must be a non-empty provider object")
    providers = {}
    model_count = 0
    for provider_id, provider in raw.items():
        if not isinstance(provider, dict) or not isinstance(provider.get("models"), dict):
            raise ValueError(f"provider {provider_id!r} has no models object")
        models = {}
        for model_id, model in provider["models"].items():
            models[model_id] = trim_model(provider_id, model_id, model)
            model_count += 1
        providers[provider_id] = selected_fields(
            provider, {"name": "n", "api": "a", "npm": "p"}, lambda value: isinstance(value, str),
            f"provider {provider_id} has invalid ",
        )
        providers[provider_id]["m"] = models
    if model_count == 0:
        raise ValueError("models.dev input contains no models")
    return providers


def read_source(path, url):
    if path:
        data = path.read_bytes()
    else:
        request = urllib.request.Request(
            url,
            headers={"Accept": "application/json", "User-Agent": "tollarch-catalog-snapshot/1"},
        )
        with urllib.request.urlopen(request, timeout=60) as response:
            data = response.read(MAX_INPUT_BYTES + 1)
    if len(data) > MAX_INPUT_BYTES:
        raise ValueError(f"models.dev input exceeds {MAX_INPUT_BYTES} bytes")
    return data


def main():
    script_path = Path(__file__).resolve()
    repo = script_path.parents[1]
    parser = argparse.ArgumentParser(description="Generate Tollarch's trimmed models.dev snapshot")
    parser.add_argument("--input", type=Path, help="use a recorded models.dev API response")
    parser.add_argument("--prices-input", type=Path, help="use a recorded response of the second output; without it, --input alone gives the prices")
    parser.add_argument("--record-input", type=Path, help="preserve the exact downloaded input")
    parser.add_argument("--record-prices-input", type=Path, help="preserve the second downloaded input")
    parser.add_argument("--output", type=Path, default=repo / "internal/catalog/models_dev_snapshot.json")
    parser.add_argument("--source-url", default=DEFAULT_SOURCE_URL)
    parser.add_argument("--prices-url", default=DEFAULT_PRICES_URL)
    parser.add_argument("--captured-at", default=datetime.datetime.now(datetime.timezone.utc).date().isoformat())
    args = parser.parse_args()

    captured_at = datetime.date.fromisoformat(args.captured_at).isoformat()
    input_bytes = read_source(args.input, args.source_url)
    if args.record_input:
        args.record_input.write_bytes(input_bytes)

    snapshot = {
        "schema_version": 1,
        "source_url": args.source_url,
        "captured_at": captured_at,
        "input_sha256": hashlib.sha256(input_bytes).hexdigest(),
        "generator_sha256": hashlib.sha256(script_path.read_bytes()).hexdigest(),
        "providers": trim_catalog(load_feed(input_bytes)),
    }
    warnings = drop_undeclared_zeros(snapshot["providers"])
    if args.prices_input or not args.input:
        price_bytes = read_source(args.prices_input, args.prices_url)
        if args.record_prices_input:
            args.record_prices_input.write_bytes(price_bytes)
        snapshot["prices_url"] = args.prices_url
        snapshot["prices_sha256"] = hashlib.sha256(price_bytes).hexdigest()
        warnings += apply_prices(snapshot["providers"], load_feed(price_bytes), captured_at)
    add_second_names(snapshot["providers"])
    for warning in warnings:
        print(f"warning: {warning}", file=sys.stderr)
    encoded = (json.dumps(snapshot, allow_nan=False, ensure_ascii=False, sort_keys=True, separators=(",", ":")) + "\n").encode()
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_bytes(encoded)
    print(f"wrote {args.output} ({len(encoded)} bytes)")
    print(f"input_sha256={snapshot['input_sha256']}")
    print(f"generator_sha256={snapshot['generator_sha256']}")
    print(f"captured_at={captured_at}")


if __name__ == "__main__":
    main()
