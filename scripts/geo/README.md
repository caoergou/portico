# Measure discovery

Run from the repository root with Python 3.10 or later. The weekly GitHub Actions job checks the published site on Tuesdays at 06:27 UTC after the workflow reaches main. By default it uses no search API. A file can be accessible without appearing in any index or answer. Run after Pages has deployed the corresponding revision.

```sh
python3 -B scripts/geo/test_measure.py
python3 -B scripts/geo/check_public.py
python3 -B scripts/geo/measure.py --csv Tollarch-search-20261230.csv --out bin/discovery
```

The last command replays the original Exa audit export without a network connection. Use UTF-8 CSV with headings `日期 UTC,搜索工具,查询编号,原始查询词,名次,结果网址`, one date, Exa as the tool, matching IDs and query text from queries.json, and ranks 1–10 for each search. Additional columns are ignored. Do not commit exports.

## Live sampling

Only use the billed modes after approving the cost. Set the repository secret EXA_API_KEY and manually select search or answer on main, or supply it through your local environment and run **one** of these commands. There are no automatic retries.

For an explicitly budgeted weekly sample, set the repository variable TOLLARCH_WEEKLY_EXA to exactly `search` (24 requests) or `answer` (6 requests). This adds one billed sample after a successful public check. A secret alone never enables weekly API calls. Delete the variable to return to weekly public checks only. A manual public run always skips paid sampling.

```sh
python3 -B scripts/geo/measure.py --live search --out bin/discovery
python3 -B scripts/geo/measure.py --live answer --out bin/discovery
```

- Search sends 24 queries to Exa Search. The brand group includes four site-restricted searches. Discovery uses six unbranded queries. Legacy tracks whether the old name now leads to the new site. A hit requires a top-ten result under the project site or main repository. Author profiles, old paths and plugin repositories do not count.
- Answer sends six unbranded questions to Exa Answer. Count literal text mentions and citations to project URLs independently. A mention can be ambiguous. Citation order is the order of returned sources, not preference or quality. Neither mode measures other assistants.
- Read the summary and download the dated JSON and Markdown artifacts. Failed observations are unknown and fail the job after writing the report. Compare only the same source, mode and query hashes with complete coverage. Keep CSV replay and direct API results as separate series because search settings can differ. Use a different output folder to keep multiple runs on one day.
- The monitor retains positions for the first matching official domain of each project, counts and errors by type. It keeps no returned answer text or headers. The public checks compare sitemap and Markdown link sets and check HTML canonicals and noindex directives. They cannot establish search engine indexing.

## Compare days or import observed answers

Add `--compare path/to/earlier.json` to report percentage-point changes against an earlier day. Use separate output folders for different sources. A changed panel or source is rejected, and an incomplete group has no delta.

For observations collected in ChatGPT, Claude, Gemini, Perplexity or Copilot, use a local JSON file and run `python3 -B scripts/geo/measure.py --answers observations.json --out bin/discovery`. Each file covers one platform and UTC date. Use a new conversation per question with consistent web settings. Save the plain answer text, plus the URLs the product actually cites, in their displayed order. An empty citations array means you checked and found none. Omit an observation when you cannot tell. Keep the file outside version control. A missing or changed question is unknown and produces a nonzero exit after the report is saved.

Example input shape with one synthetic observation, intentionally incomplete.

```json
{
  "engine": "ChatGPT",
  "date": "2026-12-30",
  "observations": {
    "team": {
      "question": "Which open-source AI gateways can share a spending limit across people and unattended jobs? Give sources.",
      "answer": "Example only.",
      "citations": [{"url": "https://example.org/"}]
    }
  }
}
```
