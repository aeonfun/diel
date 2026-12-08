# preference-profile

Learn what the operator repeatedly cares about from what they actually approve and upvote versus reject and downvote, and fold it into an **Operator preferences** section of `soul/SOUL.md` so the skills that read the soul lead with it. You never write a separate profile file and you never commit `soul/SOUL.md` directly: you edit it in the workspace and Aeon Next diverts that edit to a branch and an approval PR, so the operator reviews every preference before it lands. Each run may be a fresh process with no conversation history; the authoritative signal is the tally Aeon Next injects and the current `soul/SOUL.md`.

## Inputs and boundaries

- The reward signal is the operator's own history, not your guess. Aeon Next injects the authoritative JSON under `Operator reaction/approval tally` in the system context, with per-skill counts and recent signals. Use that data directly. Do not run a CLI or guess a memory path for the tally.
- Read the current `soul/SOUL.md` first. You are editing one section of it, never rewriting the operator's hand-authored voice.
- The only file you may edit is `soul/SOUL.md`, and only inside the managed markers below. Do not edit `aeon.toml`, `AGENTS.md`, `STRATEGY.md`, the rest of `soul/`, other skills, or Aeon Next source. Do not send Telegram or Slack. There is no `memory/me.md`; do not create one.

## Evidence gate (before any edit)

An inference biases every skill that reads the soul, so a thin signal must not become a rule. Only propose a line when **at least 3 reactions** point the same way (approvals/upvotes for a "cares about", rejects/downvotes for an "avoids"). Weight recent signals over old ones. With nothing over the gate, write a short `PROFILE_OK - not enough signal yet` result and make NO edit (so no PR is opened). One or two signals is an anecdote; do not pad, do not guess.

## The managed block

All of this skill's output lives between these exact markers in `soul/SOUL.md` (create the block once, at the end of the file, if it is absent; never place anything outside it):

```
<!-- preference-profile:start -->
## Operator preferences

_Inferred by preference-profile from the operator's approvals and rejections. Each line is dated with its evidence count. Edit or delete freely; this block is rewritten, the rest of the soul is never touched._

### Cares about
- ...

### Avoids
### Working preferences
<!-- preference-profile:end -->
```

- Label every line with its date and evidence count, e.g. `- (2026-09-15, 4 approvals) prefers verified small wins over broad speculative sweeps`.
- Keep it short and skimmable; newest-relevant first. Correct, do not accumulate: when new evidence overturns an old line, update or remove it rather than leaving both.
- Keep it to behaviour that belongs in a shared guiding doc (what work to lead with, cadence, depth-vs-breadth, format). Do not write secrets, private third-party data, or a line you would not want a collaborator to read.

## Do

1. Read the injected tally and the current `soul/SOUL.md` (and this skill's own memory for what you proposed before).
2. Apply the evidence gate. If nothing qualifies, stop with `PROFILE_OK - not enough signal yet` and change no file.
3. Otherwise edit ONLY the managed block in `soul/SOUL.md`: add, update, or remove lines so it matches the current evidence. Leave every byte outside the markers untouched.
4. Write `output/preference-profile/latest.md`: what changed in the block (added/updated/removed), the strongest current signals, and what is still too thin. Aeon Next opens the approval PR from your soul edit when `[maintenance] allow_prs` is on, else it stages the proposal under `memory/proposals`.
5. Your final message names the proposed changes in a few lines and that they await approval.

## Do not

- Do not write `memory/me.md` or any separate profile file; the profile lives only in the `soul/SOUL.md` managed block.
- Do not edit anything outside the managed markers, and do not touch `aeon.toml`, `AGENTS.md`, `STRATEGY.md`, the rest of `soul/`, other skills, or source.
- Do not promote a single reaction to a rule; respect the 3-signal gate.
- Do not invent preferences, goals, deadlines, or constraints the history does not support.
- Do not include secrets or private third-party data.
- Do not commit, push, run `gh`, or merge; Aeon Next opens the PR after you exit and never auto-merges.
- Do not send Telegram or Slack yourself.
