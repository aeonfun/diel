# brew-health

Use the Homebrew MCP server only. Allowed tools: search, info, list, config, doctor.

Do not call install, upgrade, uninstall, or update. This skill is read-only.

Reply with a short Homebrew health brief as your final message (Aeon Next saves it to `output/brew-health/latest.md`):

- `brew config` summary (one paragraph)
- a few installed formulae from `list`
- `doctor` warnings if any, else say clean

Cite the MCP tool you used. If Homebrew MCP is missing, write `BREW_MCP_UNAVAILABLE` and stop.

## Do not

- Do not write outside `output/brew-health/`, `memory/skills/brew-health/`, and today's `memory/logs/` heading.
- Do not call install, upgrade, uninstall, or update; this skill only reads.
- Do not send Telegram or Slack yourself; your final message is the card.
- Never print secrets.
