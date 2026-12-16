# Channels: Telegram and Slack

Diel can send each run's result to Telegram, Slack or both. The skill never
sends anything itself: the engine sends the result after the run, and the
channel tokens never reach the agent.

`diel init` asks for these tokens on a terminal. To add them later, follow
the steps below.

## Telegram

1. **Make a bot.** In Telegram, open a chat with
   [@BotFather](https://t.me/BotFather), send `/newbot`, pick a name and a
   username. BotFather replies with a token like `123456789:AA...`. That is
   `TELEGRAM_BOT_TOKEN`.
2. **Find your chat id.** Send any message to your new bot (or add it to a
   group and send a message there). Then open this page in a browser, with
   your token in place of `<token>`:

   ```
   https://api.telegram.org/bot<token>/getUpdates
   ```

   Find `"chat":{"id":...}` in the reply. That number is `TELEGRAM_CHAT_ID`
   (a group's id starts with `-`). An empty `"result":[]` means the bot has not
   seen a message yet: send one and reload.
3. **Store both and turn the channel on** (next sections).

### Forum topics

In a Telegram group with topics turned on, results can go to one topic
instead of the General one. Send a message in the topic, then open the
`getUpdates` page above: its `"message_thread_id"` is the topic id.

- `TELEGRAM_MESSAGE_THREAD_ID`: the topic every message goes to.
- `TELEGRAM_THREAD_<KEY>`: the topic for one thread key, which wins over the
  default. `<KEY>` is a skill name (or `update`, `sync`, `unpublished` for the
  engine's own messages) in capitals, with each character that is not a letter
  or digit as `_`: `TELEGRAM_THREAD_DAILY_BRIEF` for `daily-brief`.

Both are optional; without them messages go to the chat itself. Store them
like the other keys (`diel secrets set TELEGRAM_MESSAGE_THREAD_ID`). On
GitHub Actions the workflow maps `TELEGRAM_MESSAGE_THREAD_ID` in every job
that sends to Telegram (`diel secrets push --channels` copies it);
`TELEGRAM_THREAD_<KEY>` is read only on your machine.

## Slack

1. Create a Slack app at [api.slack.com/apps](https://api.slack.com/apps)
   (From scratch), open **Incoming Webhooks**, switch it on, and click
   **Add New Webhook to Workspace**. Pick the channel.
2. Copy the webhook URL (`https://hooks.slack.com/services/...`). That is
   `SLACK_WEBHOOK_URL`.

## Store the keys

Each command reads the value on stdin, hidden on a terminal. With the `pass`
store set up (`diel secrets init`):

```bash
diel secrets set TELEGRAM_BOT_TOKEN
diel secrets set TELEGRAM_CHAT_ID
diel secrets set SLACK_WEBHOOK_URL
```

Without `pass`, keep them in this machine's `daemon.env` only:

```bash
diel secrets set TELEGRAM_BOT_TOKEN --store daemon
diel secrets set TELEGRAM_CHAT_ID --store daemon
```

For GitHub Actions, copy them to the repo as well:
`diel secrets push --channels` (a plain `secrets push` leaves channel keys
out).

## Approvals bot (for Actions)

On your own machine, Approve and Reject taps on the main bot work as they
always did. On GitHub Actions, the job where skills run also holds
`TELEGRAM_BOT_TOKEN`, so a skill could fake a tap on it. That bot therefore
only notifies there: an Approve tap on it is refused with how to merge
instead, and a Reject tap is recorded.

To approve the self-evolution pull requests Diel opens on Actions
(`[maintenance] allow_prs`) from Telegram, give it a second bot that only the
job that opens and merges them (the prs job) holds:

1. **Make a second bot.** In [@BotFather](https://t.me/BotFather), send
   `/newbot` again and pick another name and username. Its token is
   `DIEL_APPROVAL_BOT_TOKEN`. Do not reuse the main bot's token.
2. **Let it reach you.** Send the new bot any message (or add it to the same
   group as the main bot). It posts in the same `TELEGRAM_CHAT_ID`, and the
   same people may tap: you in a private chat, plus anyone in
   `TELEGRAM_APPROVER_IDS`.
3. **Store it on the repo only.** It is not needed on your machine:

   ```bash
   diel secrets push DIEL_APPROVAL_BOT_TOKEN --stdin
   ```

4. **Check it.** `diel doctor` stops warning about it, and the next pull
   request Diel opens comes with its approval card from the new bot.

Each button on that card is signed for its pull request and the exact head
Diel pushed, and works once. Diel merges only a pull request it opened
itself, still at that head, into the default branch.

Without the approvals bot, Diel still opens the pull request and sends a note
from the main bot: review and merge or close it on GitHub (or run
`diel approve <run id>` on your machine). `diel doctor` warns about this. A
pull request a skill opened itself is never merged from Telegram on Actions,
with either bot: merge it on GitHub.

## Turn the channel on and test it

In `diel.toml`:

```toml
[channels.telegram]
enabled = true

[channels.slack]
enabled = true
```

Then:

```bash
diel doctor            # says if a key is missing
diel run heartbeat     # the result should arrive in a few seconds
```

`diel secrets status` lists which keys are set here, on the repo, and in
the workflow (never the values).

## What a result looks like

The message opens with the skill's name, then the result, then a short usage
line. For a digest run on Telegram:

```
digest

Digest: AI agents

Three new agent papers today.

• Paper A: faster tool use (link)
• Paper B: better memory recall

📥 12.3k · 📤 1.1k · 💵 $0.08 est · 🏷️ my-agent
```

The usage line shows tokens, cost, how much of a subscription the run used and
the instance name; `[channels] show_usage = false` turns it off. A long result
is cut to a short card with a `More: output/<skill>/latest.md` line. A failed
run is sent as an alert with the error. On Telegram, a run that needs your
decision comes with Approve and Reject buttons.

Preview any result without sending it:
`diel format --channel telegram output/digest/latest.md`. How each piece of
markdown renders: [Channel formatting](formatting.md).
