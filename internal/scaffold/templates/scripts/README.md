# scripts/

Helper executables a skill shells out to (shell, Python, anything with a
shebang). A skill invokes one by relative path from the workspace root, e.g.
`scripts/stage-deploy.sh` or a bare root-level `./ghsa-read`; the canonical home
is here so the framework can treat them as one surface.

These are operator-authored code, not data. Aeon Next treats `scripts/` the same
way it treats `soul/` and `skills/`:

- Running a script is an unrestricted read - any skill may execute one.
- Writing or changing a script is a self-modification. It is proposal-routed
  and reviewed like a skill or soul edit, and only a skill granted the `skills`
  write scope (or an explicit `permissions.write = ["scripts"]`) may do it.

Keep the executable bit set on scripts you commit. Empty on purpose otherwise.
