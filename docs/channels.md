# Channels: Telegram and Slack

Aeon Next can send each run's result to Telegram, Slack or both. The skill never
sends anything itself: the engine sends the result after the run, and the
channel tokens never reach the agent.

`aeon init` asks for these tokens on a terminal. To add them later, follow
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

## Slack

1. Create a Slack app at [api.slack.com/apps](https://api.slack.com/apps)
   (From scratch), open **Incoming Webhooks**, switch it on, and click
   **Add New Webhook to Workspace**. Pick the channel.
2. Copy the webhook URL (`https://hooks.slack.com/services/...`). That is
   `SLACK_WEBHOOK_URL`.

## Store the keys

Each command reads the value on stdin, hidden on a terminal. With the `pass`
store set up (`aeon secrets init`):

```bash
aeon secrets set TELEGRAM_BOT_TOKEN
aeon secrets set TELEGRAM_CHAT_ID
aeon secrets set SLACK_WEBHOOK_URL
```

Without `pass`, keep them in this machine's `daemon.env` only:

```bash
aeon secrets set TELEGRAM_BOT_TOKEN --store daemon
aeon secrets set TELEGRAM_CHAT_ID --store daemon
```

For GitHub Actions, copy them to the repo as well:
`aeon secrets push --channels` (a plain `secrets push` leaves channel keys
out).

## Turn the channel on and test it

In `aeon.toml`:

```toml
[channels.telegram]
enabled = true

[channels.slack]
enabled = true
```

Then:

```bash
aeon doctor            # says if a key is missing
aeon run heartbeat     # the result should arrive in a few seconds
```

`aeon secrets status` lists which keys are set here, on the repo, and in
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
`aeon format --channel telegram output/digest/latest.md`. How each piece of
markdown renders: [Channel formatting](formatting.md).
