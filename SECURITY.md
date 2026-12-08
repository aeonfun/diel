# Security policy

Aeon Next runs an AI agent unattended, with your model logins, repo tokens and
skill secrets close by. If you find a way to get around its guards, please tell
us privately first.

## Reporting a vulnerability

Please do not open a public issue for a security problem. Use GitHub's private
vulnerability reporting:

**[Report a vulnerability](https://github.com/aeonfun/aeon-next/security/advisories/new)**
(repo, **Security** tab, **Report a vulnerability**). Only the maintainers see
it, so a fix can ship before the details are public.

If you cannot use the form, email **aaron@aeon.fun**.

Please include what you can:

- The command, skill, workflow or file affected (a path is best).
- `aeon --version`, your OS, and whether it ran locally or on GitHub
  Actions.
- Steps to reproduce, or a small proof of concept.
- What an attacker gains: a secret read, a write outside a skill's write scope,
  a third-party send with outbound off, code run outside the sandbox, a
  cross-repo write, and so on.

We aim to reply within 7 days and to give a first assessment within 14. This
is a small project, so these are best effort. We follow coordinated
disclosure and credit you in the advisory unless you would rather stay
anonymous.

## Supported versions

Fixes land on `main` and ship in the next release. Run `aeon update` to
move an instance to it ([Updating](docs/updating.md)). Older releases do not
get fixes.

## Scope

In scope:

- A skill or run reading a secret it was not given, or getting a credential
  without a grant.
- A run changing files outside its write scope without being reverted and
  flagged, or publishing a commit the skill made itself.
- A third-party send while `[security] outbound` is `off`, or an `approve` draft
  sent without a valid approval.
- Escaping the macOS run sandbox.
- The Actions workflow handing the run job a token it should not hold.
- The installer or `aeon update` accepting a download whose checksum does
  not match.

Out of scope:

- Your own setup choices: outbound turned on, the sandbox turned off, an
  over-wide grant or token, a public repo holding private data.
- Bugs in omp, GitHub Actions or a model provider; report those to them.
- A skill giving a wrong answer. That is a bug, not a vulnerability: open a
  normal issue.

How the guards work: [What a run is](docs/runs.md) and [Actions](docs/actions.md).
