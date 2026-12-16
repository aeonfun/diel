# Google Patch Rewards Program: what the skill works from

Source of truth: the rules text in `google/bughunters` (`bughunters/articles/about/rules/open-source/patch-rewards-program-rules.md`, rendered at https://bughunters.google.com/about/rules/open-source/patch-rewards-program-rules) and the scope list `patch-rewards-program/scope.md`. The helper keeps the last copy it read in `memory/patch-rewards/rules.md`; when that copy and this file disagree, the rules text wins and the card says so.

## Scope

- **Tier 1, listed:** about 95 projects in `scope.md`, grouped by area. "Core infrastructure data parsers" (libpng, libjpeg-turbo, giflib, zlib, libxml2, protobuf, flatbuffers, grpc, libpcap, libwebp, libtiff, libjxl, libvpx, libogg, libavif, ffmpeg, ...) carry the 3x memory-safety multiplier. Others: Envoy, httpd, nginx, lighttpd, Postfix, Exim, Dovecot, Chromium, AOSP, OpenSSL, NSS, Tink, ICU, re2, elfutils, libzip, lz4, TensorFlow, BoringSSL, nsjail, OpenSSH, OpenVPN, BIND, c-ares, WordPress, Drupal, Joomla, Magento, Django, Go, Flask, Jinja, Werkzeug, Angular, Struts, Linux kernel, liburing, pip, npm, apt, GCC, LLVM, binutils, xz, zstd, bzip2, tar, 7z, and more. This list is a sample; the full list is in `scope.md`, which `lookup` reads.
- **Tier 1, by report:** any open source project that received a security vulnerability report from Google (Project Zero and similar), for patches that help fix that vulnerability. The claim must cite the report link or ID.
- **Tier 2:** every project integrated into OSS-Fuzz (about 1,300; 41 are `disabled: true` and are skipped). Whether a disabled or merely listed project counts is an open question to Google (google/bughunters issue #70). Since 2026-10-01, new OSS-Fuzz integrations and fuzz harnesses are not eligible; qualifying patches inside those projects are.

## Rewards

| Category | Tier 1 | Tier 2 |
|---|---|---|
| S0 complicated, high-impact, almost certainly prevents major vulnerabilities | $15,000 | $5,000 |
| S1 moderately complex, compelling security benefit | $7,500 | $1,337 |
| S2 modest complexity, or fairly speculative gains | $2,000 | $500 |
| S3 "one-liner special": small but has security merit | $500 | $100 |

- Range $100 to $15,000, always at the Rewards Panel's discretion (complexity, impact, tier).
- Until the end of 2026, secure-by-design memory-safety improvements on tier 1 get 2x, or 3x on "Core infrastructure data parsers" (not cumulative; never on S3). Google does not say whether the deadline applies to the merge or the submission date, so plan for submission: a patch must be merged by 2026-12-01 to age the required month in time.
- The panel may split a reward with the maintainers when their review work was substantial. Rewards can be donated to charity; unclaimed rewards go to charity after 12 months.
- Public data points: Google reported $108,674 paid in the first half of 2025 with 5 memory-safety multipliers claimed; a $2,000 award was posted in January 2026.
- Published examples: Apache Struts OGNL allowlist sandbox, 6 PRs batched, $10,000. rs/cors preflight DoS fix, $5,000 (an older scope category).

## What qualifies

- Privilege separation or sandboxing improvements.
- Memory allocator hardening.
- Cleanups of integer arithmetic.
- Systematic fixes for classes of race conditions.
- Elimination of error-prone design patterns or library calls.
- Contextual auto-escaping in templates; changes that enable nonce-based CSP in web apps.
- Secure-by-design memory safety: the Safe Buffers model (C-style buffers to C++ containers, `-Wunsafe-buffer-usage` against backsliding); replacing C++ parsers of untrusted input with Rust equivalents; Rust scaffolding plus one real feature in Rust; Rust/C++ bindings (bindgen, cbindgen, cxx) with accurate safety comments; removing or encapsulating `unsafe` in Rust crates.
- Refactors that make security properties easier to reason about.
- A reactive patch for a single vulnerability: case by case only.

## What does not

- Patches not yet merged, or merged less than one month ago, or more than 12 months old.
- Patches the maintainers reverted. The program will not help get a patch accepted.
- One-liners that fix non-exploitable crashes, including resource exhaustion or DoS crashes.
- New OSS-Fuzz integrations and fuzz harnesses (since 2026-10-01).
- Work that used Alphabet proprietary, confidential or need-to-know information.
- Projects outside scope (unless Google filed a vuln report against them).
- Many small submissions where one batch would do: at most 3 submissions per person per month, and the program asks for batched submissions.

## Submitting

1. Get the patch merged upstream through the project's normal process, following its coding, testing and submission standards.
2. Wait until it has been merged and unreverted for one month (and is under 12 months old).
3. Submit through https://bughunters.google.com/report/patch_rewards, signed in with a Google account. Each submission becomes a Google Issue Tracker ticket; questions, status and appeals happen on that ticket. An appeal needs new, significant technical information.

Form fields, from the published submission exports:
- Improvement category: "Submission title"; "Please select the best-matching category" (the qualifying classes above, or Other).
- Patch details: "Specify project" (a dropdown of scope areas); "Project name"; "Patch name or short description"; "Links to the diffs of the patch" (several PR URLs in one field is fine: Struts listed 6); "Complexity" (seen: High effort or complexity, Modest effort or complexity); "Impact" (seen: Almost certain to prevent major vulnerabilities in the affected code, Compelling security benefits); "Tell us more about the patch" (free text, markdown).
- Credit (a URL or name), or a private submission.
- For a Google-filed vulnerability: the report link or ID.

No turnaround time is published. After a reward Google may ask to publish the write-up in `google/bughunters` (opt-in, PII redacted).

## Payment

- Two routes, chosen in the Bug Hunters profile under Payment Options: **Bugcrowd** (Google marks it preferred) or Google's own payments ("Legacy": the p2p-vrp finance team enrolls you, contact p2p-vrp@google.com, paid within 1-2 weeks of the decision).
- Bugcrowd: bank transfer or PayPal; an 8-hour hold per reward; a payout threshold up to $10,000; paid within 24 hours of scheduling. A non-US person (for example a Canadian resident) files Bugcrowd's online W-8BEN substitute once, with a treaty claim if the country has one; it cannot be edited after submission.
- Amounts are in USD. Contact details are needed to pay even for a private submission.

## Where Google-filed reports are listed (tier 1 by report)

- Big Sleep tracker: https://issuetracker.google.com/savedsearches/7155917 (Google's AI bug finder; ffmpeg, Ghostscript and others; HTML only). Google has said ffmpeg Big Sleep findings are PRP-eligible.
- Project Zero: https://projectzero.google/reporting-transparency.html (weekly HTML table of reported issues and deadlines) and the issue tracker at https://project-zero.issues.chromium.org (fixed issues go public up to 30 days after the fix).
- Google Security Research advisories: `gh api repos/google/security-research/security-advisories --paginate` (many target closed products; keep the open source ones).
- Unconfirmed: whether bugs auto-filed by OSS-Fuzz count as "a report from Google". Treat an OSS-Fuzz project as tier 2 unless a human Google report exists.

## Eligibility

- No PRP rule bans AI-assisted patches, but the Code of Conduct makes the submitter accountable for anything an AI tool produced. Google paused OSS VRP product reports on 2026-10-01 over a flood of invalid automated reports; expect the panel to be strict.

- 18 or older. No individuals or entities on sanctions lists or in sanctioned territories; no rewards to Russia or Belarus. Tax is the recipient's responsibility.
- Core developers of in-scope projects may claim their own patches. Submissions can be private (no public credit).
- Google Payments payees who are not US tax residents confirm the work was not performed in the US.
- The program is experimental and discretionary and can be cancelled at any time.
