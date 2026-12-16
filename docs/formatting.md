# Channel formatting

A skill's final message is ordinary markdown. Diel converts it to each
channel's native format when it delivers the result
(`internal/channels/format`). Skills never format for a channel.

Preview any result without sending it:

```sh
diel format --channel telegram result.md         # Telegram HTML parts
diel format --channel telegram --rich result.md  # Telegram rich message blocks (JSON)
diel format --channel slack --title digest -     # Slack webhook payload (JSON) from stdin
```

`--severity warn` or `--severity error` adds the `[WARN]` or `[ERROR]` label
a delivered message of that severity carries (`info`, the default, adds none).

## Rules for skills

- Write standard markdown.
- Link with `[label](url)`. Only `http`, `https`, `mailto` and `tg` links become
  links; a relative path shows as `label (path)`.
- Keep tables narrow. Up to 48 characters per row (and no links in cells) is
  laid out as an aligned monospace block; anything wider becomes one line per
  row.
- Nest lists at most 2 levels.
- No raw HTML. It is escaped and shows as literal text.
- Do not escape characters or format for a channel yourself.
- Do not size the result for a message limit. Long results are split.

## Cards

A skill with a long result writes it to `output/<skill>/latest.md` and a short
card to `output/<skill>/card.md` in the same run; Diel sends the fresh card
instead of the result (`internal/runner/notifycard.go`). Exactly
`DIEL_NOTIFY: none` in `card.md` keeps a successful run quiet. A card left
by an earlier run is never sent again, and a failed run sends its result.

The shape lives in the scaffolded `AGENTS.md`: the outcome in one plain
sentence, at most 3 one-line items with their proof, a question only when the
operator must decide, under 500 characters.

A skill does not need to write a card. A successful run with no fresh
`card.md` sends its result, and a card or result over 600 characters is
shortened by a structured builder (`structuredCard`, no model call) to at most
520 characters plus a `More: output/<skill>/latest.md` line. It works on the
markdown, so the HTML, Slack and rich Telegram outputs all get the same card:

- The first heading (the title) and the first paragraph (the outcome line) are
  kept whole; one paragraph too long for the budget is cut at a whole line, or
  at a word with an ellipsis.
- Then whole blocks in order while they fit: list items, paragraphs, table rows,
  fenced code. A list or table keeps its first 3 items or rows and ends with
  `+N more`. A block that does not fit stops the card.
- A heading is only sent with content under it, so a card never ends on an empty
  heading. Sections that are empty or only say `none` or `n/a` are dropped.
- Nothing is cut inside a code fence, link or emphasis.
- A result of 600 characters or less is sent byte for byte.

## What each construct becomes

| Markdown | Telegram (HTML) | Slack (mrkdwn) |
|---|---|---|
| `# Heading` (any level) | `<b>Heading</b>` | `*Heading*` (emphasis inside dropped) |
| `**bold**`, `__bold__` | `<b>bold</b>` | `*bold*` |
| `*italic*`, `_italic_` | `<i>italic</i>` | `_italic_` |
| `~~strike~~` | `<s>strike</s>` | `~strike~` |
| `` `code` `` | `<code>code</code>` | `` `code` `` |
| fenced block with language | `<pre><code class="language-go">...</code></pre>` | ` ``` ` block (language dropped) |
| `> quote` | `<blockquote>quote</blockquote>` | `> quote` |
| `[t](https://u)` | `<a href="https://u">t</a>` | `<https://u\|t>` |
| `<https://u>` | `<a href="https://u">https://u</a>` | `<https://u\|https://u>` |
| `[t](relative/path)` | `t (relative/path)` | `t (relative/path)` |
| `- item` | `• item` | `• item` |
| nested `- item` | indented `◦ item` | indented `◦ item` |
| `1. item` | `1. item` | `1. item` |
| `- [ ] task` / `- [x] task` | `☐ task` / `☑ task` | `☐ task` / `☑ task` |
| narrow table | `<pre>` with aligned columns | ` ``` ` block with aligned columns |
| wide table, or links in cells | bold header row, then `a \| b` per row | `*a* \| *b*` header, then `a \| b` per row |
| `---` | `────────` | `────────` |
| `\*` (backslash escape) | `*` | `*` |
| `<`, `>`, `&` in text | `&lt;`, `&gt;`, `&amp;` | `&lt;`, `&gt;`, `&amp;` |

Line breaks are kept as written; paragraphs are not reflowed. Inside code spans
and fences nothing is converted, only `<`, `>` and `&` are escaped.

## Delivery

**Telegram.** The message is sent with `parse_mode: HTML`: the title (with a
`[WARN]` or `[ERROR]` label for those severities) in bold, a blank line, then the
converted body. A successful run whose whole result is one all-clear line (`HEARTBEAT_OK`, `IMPROVE_QUIET - ...`, `<SKILL>_SKIP`) sends nothing, like a `card.md` of `DIEL_NOTIFY: none`; a failed run always sends. A run's own result message carries no `[WARN]` label: why it
warned (`⚠️ ran on openai-codex after refusal`, stripped capabilities) ends its
footer line instead, after the usage and instance name. Workspace paths the body
names (`output/<skill>/latest.md`) are sent as links to the file on the
instance's GitHub branch when the run publishes it or git tracks it. Link
previews are off unless `[channels.telegram]
link_previews = true`. A message over one Telegram message (3900 bytes of HTML)
is split into parts, preferring a blank line, then a newline, then a space; each
part closes the tags open at the cut and reopens them in the next part, so a code
block or quote split across messages renders in both. Each part ends with
`(i/N)`. If Telegram still refuses a part's markup (`400 can't parse entities`),
that part is sent again as plain text, tags removed, so it arrives readable.
The run still counts as delivered, but its Telegram receipt in
`.diel/<run-id>/notify.json` reads `ok (plain fallback: 1 of 2 parts)`, and
`diel doctor` warns about any such run in the last 14 days so the construct
the converter got wrong can be found with `diel format --channel telegram`.

**Telegram rich messages (default on).** Unless `[channels.telegram]
rich_messages = false` is set, the same markdown is sent through
`sendRichMessage` as one message of blocks, so a long card needs no `(i/N)` split. The title is a size-3 heading
(left out when it repeats the card's first heading, ignoring case and a trailing
date), a markdown `#` is a size-3 heading and `##` or deeper is a bold line, the
usage footer line is a divider plus a small grey footer block, lists nest, task
items get checkboxes, numbered items keep their numbers, a quote is a block
quotation, `---` a divider, and a table is a real table (links inside cells
work, there is no 48-character width rule). A fenced block over 24 lines is
wrapped in a collapsed "Code (N lines)" details block. Telegram's documented
limits apply: 32768 characters, 500 blocks, 16 nesting levels, 20 table
columns. A message over any of them is sent as HTML parts as above, and so is
one Telegram refuses with an API error (for example a bot that cannot send rich
messages yet). The receipt then reads `ok (rich fallback: over the text
limit)` or `ok (rich fallback: api error)`; a plain fallback inside the HTML
retry keeps its own receipt. A network error is not retried as HTML, so a
message that may have arrived is never sent twice. Preview with
`diel format --channel telegram --rich [--footer TEXT]`.

The rich card also gets a few touches that the HTML and Slack output never see.
The title opens with an emoji from the skill name (digest 📰, heartbeat 💓,
github-monitor 🐙, changelog 📝, competitor-monitor 🔭, mention-radar 📡,
fetch-tweets 🐦, followup-patrol 🔁, evolve 🧬, improve 🛠️, skill-health 🩺,
memory-flush 🧹, anything else 🤖), after a `[WARN]` or `[ERROR]` label and never
doubled when the title or heading already has one; when the title is dropped as
a repeat, the emoji goes on the card's heading. The first paragraph (the outcome
line, under any heading, short, with more content after it) is a block
quotation. A bare `http(s)` URL in text becomes a link labeled with its host
only. In a list item, the words before the first ` - ` or ` : ` are bold (not
when they are over 100 characters or already hold markdown or a link). The
footer is compacted to fit one line of a phone chat (about 46 visible characters,
an emoji counting 2): the separators, `list (sub)` and the tag
emoji dropped, one space between each emoji and its text, tokens of 100k or more
without decimals (`📥 189k 📤 3.9k ♻️ 86% 💵 $0.18 my-agent`). A footer that is still too wide drops items in a fixed order
(quota, cache, output tokens, input tokens, cost) and always keeps the instance
name; a warning part stays whole on its own footer line. Telegram's rich text
has no small-text style, so the footer block's own size is all there is.

**Approval taps (Telegram).** Two settings under `[channels.telegram]`.
`outcome_buttons` (on by default; set `outcome_buttons = false` to turn it off) replaces a decided card's Approve/Reject buttons with
one disabled button such as "Approved by owner" (`editMessageReplyMarkup`);
if Telegram refuses the disabled button, the buttons are removed instead.
`ephemeral_refusals = true` (opt-in) answers a tap by someone who is not the owner or in
`TELEGRAM_APPROVER_IDS`, in a group chat, with "Only approvers can approve
this." as an ephemeral reply only the tapper sees; it needs `[scheduler] owner
= "local"` and is ignored otherwise, since the poll must be fast.

**Slack.** Every message is Block Kit: a `header` block with the labeled title
(150 characters at most), then the body as `mrkdwn` sections of at most 3000
characters, split on paragraphs, then lines. A code block cut between sections
is closed and reopened. A message keeps within Slack's 50 blocks; sections that
do not fit are replaced by a note saying how many were left out. Approval cards
add the View PR button and the approve/reject commands after the body. The
`text` field carries the same content as one mrkdwn string for notifications.

**What the scorer sees.** The run's notify result (`.diel/<run>/notify.json`)
and the scorer's "Telegram render" and "Slack render" hold exactly the text sent:
the Telegram HTML before splitting, and the Slack `text` fallback.
