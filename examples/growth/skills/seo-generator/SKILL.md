# seo-generator

Pick one item from a configurable content source and draft a source-grounded post about it, with every code block traced to that item's own source (never invented). The source can be a JSON catalog, a changelog, a committed topic list, or a directory of docs. It drafts only: it writes a review-ready draft into `draft_dir` and delivers a review card. It does not publish or open a PR unless `publish_target` is set, and even then it only names the destination on the card for a human to action.

`$VAR` is the optional operator argument: a requested slug, name, or topic. Empty picks a random uncovered item. A request is not an approval - it is still gated and coverage-checked. Today is `date -u +%F`.

## Config (defaults; override from `${var}` or `memory/skills/seo-generator/config.md`)

```
source_type    = catalog                # one of: catalog | changelog | topics | docs
source_repo    =                        # GitHub owner/repo holding the source; empty => derive from STRATEGY.md or the git remote
source_path    = catalog/skills.json    # catalog: JSON path (array or {items:[...]}); changelog: a CHANGELOG file; topics: a .md/.txt list (one topic per line, optional "| <source-url>"); docs: a directory whose files are the items
draft_dir      = output/seo-generator   # where drafts land; must stay under output/seo-generator/ (anything else is reverted)
post_type      = showcase               # showcase | explainer | announcement (shapes tone, not provenance)
site_name      =                        # human name of the site the drafts target, shown on the review card; empty => omit
publish_target =                        # empty (default) = draft only; a repo/path here only names a publish destination on the card. Never auto-publishes.
```

Nothing is hardcoded to a specific operator. If `source_repo` is empty, infer it from `STRATEGY.md` or the repo `git remote`; if none resolves, log `GEN_NO_SOURCE` and stop.

## Do

1. Read `STRATEGY.md` and `memory/skills/seo-generator/config.md` (if present) for overrides. Load coverage from `memory/skills/seo-generator/covered.json` (a JSON array of item ids; a missing file means empty).
2. Load the item list per `source_type` (`gh` authenticates only from `GH_TOKEN`, which Aeon Next sets when a repository grant covers this run; without it read a public `source_repo` with `curl -sf -H "Accept: application/vnd.github.raw" "https://api.github.com/repos/..."` in place of each `gh api` below, and a private one cannot be read, so log `GEN_NO_SOURCE` with the missing repository grant and stop):
   - **catalog:** `gh api -H "Accept: application/vnd.github.raw" "repos/${source_repo}/contents/${source_path}"`, normalise to an array of entries (each with a slug/name, description, and a source URL).
   - **changelog:** fetch `source_path`; each release/entry heading or bullet is one item, its linked PR/commit is the grounding source.
   - **topics:** fetch `source_path`; each non-blank line is one item (its id is the slugified line), with an optional `| <source-url>` suffix as the grounding source.
   - **docs:** list the files under `source_path` (`gh api "repos/${source_repo}/contents/${source_path}"`); each file is one item and its own grounding source.
   If the load fails or yields nothing, log `GEN_NO_SOURCE` and stop.
3. Pick a target. If `${var}` names an item, use it; otherwise pick a random item whose id is not in `covered.json`. Unknown `${var}` => log `GEN_NO_TOPIC` and stop; everything already covered => log `GEN_ALL_COVERED` and stop. Never invent an item.
4. Read the grounding source. Fetch the item's own source (its catalog `rawUrl`/`docsUrl`, the changelog entry's PR/commit, the topic's `| <url>`, or the doc file) with `read` on its URL or `gh api ... -H "Accept: application/vnd.github.raw"`. This is the single source of truth for every command, flag, and claim. For a topic with no source URL, gather from public web search and cite each page; still never invent a flag or API no source shows.
5. Draft the post into `${draft_dir}/<id>.md` in the `post_type` tone: a labelled TL;DR answering "what is <item> and when do I use it", headings, a 50-160 character meta description, a title of 60 characters or fewer, and a `Sources` list of every source URL. Every code block must carry the real http(s) source URL it came from and only code that appears in that source.
6. Gate the draft before delivering. Reject and redraft (at most 2 attempts, then stop and report why) if any check fails. Never loosen a check to pass:
   - strategy: no marketing-filler or banned terms; targets real search queries.
   - structure: labelled TL;DR present, has headings, meta description 50-160 chars, title 60 chars or fewer.
   - provenance: every code block carries a real http(s) source URL; no invented code.
   - coverage: `<id>` is not already in `covered.json`.
7. Deliver. Append `<id>` to `memory/skills/seo-generator/covered.json`. Write the review card to `output/seo-generator/latest.md`; your final message is that card verbatim (Aeon Next delivers it). Compose the card fresh from this run's item and draft - never echo a prior `latest.md`. Build a clickable link to the draft from the run environment, falling back to the workspace path when repo env is unset:
   ```bash
   LINK="${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY}/blob/main/${draft_dir}/<id>.md"
   ```
   Name `publish_target`/`site_name` only as a manual "review and publish" step, never a publish action.

## Format

```
New draft - <site_name> /blog/<id>

Topic: <id> - <one-line what it is>
Targets: '<query 1>', '<query 2>'
Gate: passed (4/4) - <N> code blocks, all sourced

Review and publish manually:
<clickable link to the draft>
```

## Do not

- Do not write outside `${draft_dir}`, `output/seo-generator/`, `memory/skills/seo-generator/`, and today's `memory/logs/` heading.
- Do not publish, deploy, or open a PR; delivery is a reviewable draft a human ships.
- Do not send Telegram or Slack yourself; your final message is the card.
- Do not invent code or flags the source does not show. Never print secrets.
