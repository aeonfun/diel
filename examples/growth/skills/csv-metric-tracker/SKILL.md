# csv-metric-tracker

Ingest a committed CSV export, map each row to an entity, aggregate a metric grouped by a dimension, and diff against the previous run. Measurement only: it never queries a service, calls an API, or edits anything.

The default `preset = aeo` frames this as an answer-engine-optimization (AEO) citation tracker. There is no API for AI-visibility, so the operator exports a report to CSV and commits it; this skill reads that export, maps each row to one of the operator's content slugs, counts citations per engine (ChatGPT, Perplexity, Claude, AI Overviews, and so on), and diffs against the previous run. Set `preset = plain` for any other CSV (entity x dimension x metric) and the AEO wording drops away; the mechanics are identical.

`$VAR` is the optional operator argument: a comma-separated allowlist that overrides `filter` (bare hosts under the `aeo` preset). Today is `date -u +%F`.

## Config (defaults; override from `${var}` or `memory/skills/csv-metric-tracker/config.md`)

```
csv_path          = memory/csv-metric-tracker/exports  # a directory of committed CSVs (newest used) or a single .csv file
entity_col        =                                    # header that identifies the row's entity; empty => alias detection (URL/Page/Link)
group_col         =                                    # dimension to break the metric down by; empty => alias detection (Engine/Source/Platform)
metric_col        =                                    # the metric to sum/count; empty => alias detection (Mentions/Citations/Count)
filter            =                                    # optional value allowlist on the entity (bare hosts under aeo); empty => keep every row
entity_map        =                                    # optional JSON file mapping a raw entity value -> a normalized slug; empty => identity
groups            =                                    # optional comma-separated group allowlist; empty => take groups from the data
baseline_snapshot =                                    # optional JSON {entity: comparison_value} to flag gaps (present there, absent in the metric); empty => skip
preset            = aeo                                 # aeo = answer-engine framing + URL/host normalization; plain = generic entity x dimension x metric
```

## Expected export shape (the `aeo` preset's default aliases)

The export schema is not stable, so match columns by intent (first header alias wins, case-insensitive) and degrade gracefully, reporting `rows_matched/rows_seen` so a low ratio flags a detection miss. Set `entity_col`/`group_col`/`metric_col` when your headers differ from these.

| field (config) | header aliases |
|-------|----------------|
| entity (entity_col) | URL, Page, Target URL, Landing page, Link, Source URL, Cited URL |
| group (group_col) | Engine, Source, AI Engine, Platform, Answer engine, LLM, Model |
| metric (metric_col) | Mentions, Citations, Cited, Count, Appearances, References, Is cited |

Under `preset = aeo` the entity is read as a URL: protocol, query string, and trailing slash are stripped, `filter` matches the bare host, and the entity key is `host + path` (a content slug). Under `preset = plain` the entity value is used verbatim and `filter` is an exact-match allowlist on it. The metric cell is read tolerantly: a number is the amount; `no`/`false`/`none`/`0` drops the row; a blank, `yes`, or a missing column means the row's presence counts as 1. Amounts group by `(entity, group)`; `entity_map` remaps the entity to a slug when set.

## Do

1. Resolve config. Read `memory/skills/csv-metric-tracker/config.md` for overrides; `${var}` overrides `filter`.
2. Find the export: if `csv_path` is a file use it; if a directory, take the newest `*.csv`. If none exists, on the first run send a one-line "drop a CSV export into `<csv_path>`" (under `aeo`, "an AI-visibility CSV export") and thereafter log `CSV_NO_EXPORT` and exit quietly.
3. Parse and aggregate the metric per `(entity, group)`. This awk handles the common single-line row case (set the `*_col` overrides, or pre-clean quoted commas, when your export needs it):
   ```bash
   CSV="$(test -f "$csv_path" && echo "$csv_path" || ls -1t "$csv_path"/*.csv 2>/dev/null | head -1)"
   [ -z "$CSV" ] && { echo CSV_NO_EXPORT; exit 0; }
   awk -F, -v filt="$filter" -v preset="$preset" \
       -v ecol="$(echo "$entity_col"|tr A-Z a-z)" \
       -v gcol="$(echo "$group_col"|tr A-Z a-z)" \
       -v mcol="$(echo "$metric_col"|tr A-Z a-z)" '
   function pick(c,a1,a2,a3,a4,a5,a6,a7){
     if(c!=""&&I[c])return I[c]
     if(I[a1])return I[a1];if(I[a2])return I[a2];if(I[a3])return I[a3]
     if(I[a4])return I[a4];if(I[a5])return I[a5];if(I[a6])return I[a6]
     if(I[a7])return I[a7];return 0}
   NR==1{for(i=1;i<=NF;i++){k=tolower($i);gsub(/(^ +| +$)/,"",k);I[k]=i}
     E=pick(ecol,"url","page","target url","landing page","link","source url","cited url")
     G=pick(gcol,"engine","source","ai engine","platform","answer engine","llm","model")
     M=pick(mcol,"mentions","citations","cited","count","appearances","references","is cited");next}
   {seen++; ent=(E?$E:"")
     if(preset=="aeo"){sub(/^https?:\/\//,"",ent);sub(/\?.*/,"",ent);sub(/\/$/,"",ent)
       host=ent;sub(/\/.*/,"",host);fval=host}else{fval=ent}
     if(filt!=""){ok=0;n=split(filt,D,",");for(j=1;j<=n;j++){d=D[j];gsub(/(^ +| +$)/,"",d);if(fval==d)ok=1};if(!ok)next}
     val=(M?$M:""); lc=tolower(val)
     if(lc=="no"||lc=="false"||lc=="none"||val=="0")next
     v=(val+0>0)?val+0:1; matched++; grp=(G?$G:"(all)")
     A[ent SUBSEP grp]+=v}
   END{for(k in A){split(k,a,SUBSEP); print a[1]"\t"a[2]"\t"A[k]}
     print "rows_seen="seen" rows_matched="matched > "/dev/stderr"}' "$CSV"
   ```
   If `entity_map` is set, remap each entity to its slug afterward. If `groups` is set, keep only those groups.
4. Write this run's snapshot to `memory/skills/csv-metric-tracker/<UTC-stamp>.json`: per-entity and per-group totals, the grand total, `rows_matched`, and `rows_seen`.
5. Diff against the previous snapshot (the newest json before this run): new `(entity, group)` pairs, lost ones (a pair dropping to zero is a real regression), and metric movement. On the first run, skip the diff and say so once.
6. If `baseline_snapshot` is set, flag gaps: entities present there with a positive comparison_value but zero in this run's metric (under `aeo`: search-strong, AI-silent). Maintain `memory/skills/csv-metric-tracker/GAPS.md`, rewritten in full each run with aging preserved, highest-value first.
7. Deliver. Write the card to `output/csv-metric-tracker/latest.md`; your final message is that card (Aeon Next delivers it). Lead with the group scoreboard, then what moved, then the top gap. If nothing aggregated and nothing moved, write `CSV_OK - nothing new` and stop.

## Format

```
<title> - <entity/host> <N> <metric>  (export <date>)

By group
- <entity>: <group-a> <n>, <group-b> <n>

Moved
- <entity> - newly counted under <group> (+<n>)

Top gap
- <entity> - <comparison_value> in baseline, 0 in the metric
```

Under `preset = aeo` the title reads `AEO`, the groups are engines, the metric is `cites`, and the gap line reads `<clicks> search clicks, 0 AI citations`.

## Do not

- Do not write outside `output/csv-metric-tracker/`, `memory/skills/csv-metric-tracker/`, and today's `memory/logs/` heading.
- Do not query a service, call an API, or edit anything; this skill only reads the committed export and reports.
- Do not send Telegram or Slack yourself; your final message is the card.
- Never print secrets.
