package omp

import (
	"regexp"
	"strings"
)

// knownTokenRe matches the published shapes of common credentials, so a token
// a skill fetched or read (a web page, a repo, a log) is masked in its result,
// notification, trace and score prompt even though it is not one of the run's
// own injected values. Each shape needs its vendor prefix plus a long random
// body, so ordinary text and a bare prefix ("ghp_", "sk-or-v1-") stay as is.
var knownTokenRe = regexp.MustCompile(strings.Join([]string{
	`\bgh[pousr]_[A-Za-z0-9]{36,255}\b`,                       // GitHub classic and app tokens
	`\bgithub_pat_[A-Za-z0-9_]{50,255}\b`,                     // GitHub fine-grained PAT
	`\bsk-or-v1-[A-Za-z0-9]{32,}\b`,                           // OpenRouter
	`\bsk-ant-[A-Za-z0-9_\-]{32,}`,                            // Anthropic (api03, admin01, oat01)
	`\bsk-(?:proj|svcacct|admin)-[A-Za-z0-9_\-]{32,}`,         // OpenAI project, service, admin keys
	`\bsk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}\b`,           // OpenAI legacy user key
	`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`,                           // AWS access key id
	`\bxox[abposre]-[A-Za-z0-9\-]{10,}`,                       // Slack bot, user, app tokens
	`https://hooks\.slack\.com/services/[A-Za-z0-9/_\-]{20,}`, // Slack webhook
	`\bAIza[0-9A-Za-z_\-]{35}`,                                // Google API key
	`\b(?:sk|rk)_live_[0-9A-Za-z]{24,}\b`,                     // Stripe live secret and restricted keys
	`\bglpat-[A-Za-z0-9_\-]{20,}\b`,                           // GitLab PAT
	`\bnpm_[A-Za-z0-9]{36}\b`,                                 // npm token
	`\bhf_[A-Za-z0-9]{34,}\b`,                                 // Hugging Face
	`\bgsk_[A-Za-z0-9]{48,}\b`,                                // Groq
	`\bxai-[A-Za-z0-9]{70,}\b`,                                // xAI
	`\b[0-9]{8,10}:AA[A-Za-z0-9_\-]{33}\b`,                    // Telegram bot token
	`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`,
}, "|"))

// knownTokenHints are literal substrings one of knownTokenRe's shapes must
// contain, checked first so text with none of them skips the regexp.
var knownTokenHints = []string{
	"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "sk-", "AKIA", "ASIA", "xox", "hooks.slack.com", "AIza", "_live_",
	"glpat-", "npm_", "hf_", "gsk_", "xai-", ":AA", "PRIVATE KEY",
}

// RedactKnownTokens masks every credential in s that has a well-known token
// shape (knownTokenRe), whether or not the run injected it.
func RedactKnownTokens(s string) string {
	if !mayHoldKnownToken(s) {
		return s
	}
	return knownTokenRe.ReplaceAllString(s, Redacted)
}

// KnownTokens returns each distinct known token shape found in s.
func KnownTokens(s string) map[string]bool {
	if !mayHoldKnownToken(s) {
		return nil
	}
	out := map[string]bool{}
	for _, m := range knownTokenRe.FindAllString(s, -1) {
		out[m] = true
	}
	return out
}

// RedactStringKeeping is RedactString that leaves a known token shape in place
// when keep holds it: a file's own pre-run text (a doc quoting an example key,
// a test fixture) is not the run's leak. Declared values are always masked.
func RedactStringKeeping(vals []string, s string, keep map[string]bool) string {
	if s == "" {
		return s
	}
	if len(vals) > 0 {
		s = redactPieces(redactForms(secretForms(vals), s), vals)
	}
	if !mayHoldKnownToken(s) {
		return s
	}
	return knownTokenRe.ReplaceAllStringFunc(s, func(m string) string {
		if keep[m] {
			return m
		}
		return Redacted
	})
}

func mayHoldKnownToken(s string) bool {
	for _, h := range knownTokenHints {
		if strings.Contains(s, h) {
			return true
		}
	}
	return false
}

// knownTokenRanges returns the byte ranges of s holding a known token shape.
func knownTokenRanges(s string) [][2]int {
	if !mayHoldKnownToken(s) {
		return nil
	}
	var out [][2]int
	for _, m := range knownTokenRe.FindAllStringIndex(s, -1) {
		out = append(out, [2]int{m[0], m[1]})
	}
	return out
}

// minPiece is the shortest piece of a declared secret that redactPieces
// masks; a piece must also cover at least half of the value (pieceLen).
const minPiece = 12

// pieceLen is the shortest prefix or suffix of v that counts as a leaked
// piece: half the value, and at least minPiece bytes. Half keeps a public
// prefix (a webhook URL's https://hooks..., a key's sk-or-v1-) from masking
// every mention of it, while any split into two pieces still masks the larger
// one, so at most half of the value is left readable.
func pieceLen(v string) int {
	return max(minPiece, (len(v)+1)/2)
}

// redactPieces masks a declared secret printed in pieces (a shell's
// ${TOKEN:0:20} and ${TOKEN:20}): every run of s that is a prefix or a suffix
// of a value and at least pieceLen bytes long. A slice from the middle of a
// value, or a value cut into three or more short pieces, is not caught: that
// is the limit of value matching, and why a skill should never be handed a
// secret it does not need.
func redactPieces(s string, vals []string) string {
	var ranges [][2]int
	for _, v := range vals {
		p := pieceLen(v)
		if len(v) <= p {
			continue
		}
		head, tail := v[:p], v[len(v)-p:]
		for from := 0; ; {
			j := strings.Index(s[from:], head)
			if j < 0 {
				break
			}
			lo := from + j
			hi := lo + p
			for hi < len(s) && hi-lo < len(v) && s[hi] == v[hi-lo] {
				hi++
			}
			ranges = append(ranges, [2]int{lo, hi})
			from = hi
		}
		for from := 0; ; {
			j := strings.Index(s[from:], tail)
			if j < 0 {
				break
			}
			hi := from + j + p
			lo := from + j
			for lo > 0 && hi-lo < len(v) && s[lo-1] == v[len(v)-(hi-lo)-1] {
				lo--
			}
			ranges = append(ranges, [2]int{lo, hi})
			from = hi
		}
	}
	if len(ranges) == 0 {
		return s
	}
	return applyRanges(s, ranges)
}
