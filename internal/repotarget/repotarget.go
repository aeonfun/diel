// Package repotarget canonicalizes exact repository targets for the security
// pack. It backs `aeon tool repo-target`, which repo-radar and
// scanner skills run on every exact target before anything is fetched or cloned,
// so the feed and the scanner agree on identity.
//
//	aeon tool repo-target [--deny <target> ...] <target> [<target> ...]
//
// Prints one JSON object per target on stdout, in order. If any target is
// invalid, on an unsupported host, or canonicalizes to the same key as a
// --deny entry, prints nothing on stdout, names every rejected target on
// stderr, and exits 2, so a scoped run fails closed.
//
// --deny names a repository (any accepted form) an instance never scans,
// regardless of what a feed or an operator-supplied var selects: an instance
// whose own working repository must never become its own scan target passes
// it on every invocation. A --deny value is canonicalized the same way a
// scanned target is, so any accepted form (owner/repo, a full URL, a .git
// suffix) matches the same repository.
//
// Accepted forms:
//
//	owner/repo                                  GitHub (unchanged legacy form)
//	github.com/owner/repo, https://github.com/owner/repo[.git][/]
//	gitlab.com/group[/subgroup...]/project, https://gitlab.com/...[.git][/]
//
// The host must be exactly github.com or gitlab.com (a www. prefix is
// accepted). Everything else fails: other hosts, self-hosted instances,
// lookalikes (gitlab.com.example.org), userinfo, ports, queries, fragments,
// non-https schemes, and page URLs inside a project (/-/tree/..., /issues).
//
// Key is the ledger identity. GitHub keeps the bare owner/repo form so
// existing ledgers still match; GitLab keys carry the host, so the two can
// never collide (a GitHub owner cannot contain a dot).
package repotarget

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Usage is the argument synopsis after `aeon tool repo-target`.
const Usage = "[--deny <target> ...] <target> [<target> ...]"

var (
	githubOwner   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	githubRepo    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	gitlabSegment = regexp.MustCompile(`^[A-Za-z0-9_](?:[A-Za-z0-9_.-]{0,253}[A-Za-z0-9_-])?$`)
)

// gitlabMaxSegments is a top-level group + 19 subgroups + the project.
const gitlabMaxSegments = 21

var hosts = map[string]string{"github.com": "github", "gitlab.com": "gitlab"}

// Target is one canonical repository identity.
type Target struct {
	Provider string `json:"provider"` // github | gitlab
	Host     string `json:"host"`
	Path     string `json:"path"` // full namespace path, subgroups included
	Key      string `json:"key"`  // ledger identity
	Slug     string `json:"slug"` // per-repo file name
	WebURL   string `json:"web_url"`
	CloneURL string `json:"clone_url"`
	API      string `json:"api"`
}

// Line renders t as the helper's one-line JSON: sorted keys with ", " and
// ": " separators, the shape the earlier Python helper printed with
// json.dumps(sort_keys=True). Every value is validated ASCII.
func (t Target) Line() string {
	fields := [][2]string{
		{"api", t.API}, {"clone_url", t.CloneURL}, {"host", t.Host}, {"key", t.Key},
		{"path", t.Path}, {"provider", t.Provider}, {"slug", t.Slug}, {"web_url", t.WebURL},
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteString(", ")
		}
		k, _ := json.Marshal(f[0])
		v, _ := json.Marshal(f[1])
		b.Write(k)
		b.WriteString(": ")
		b.Write(v)
	}
	b.WriteByte('}')
	return b.String()
}

// Error is a rejected target; its text is the reason.
type Error struct{ reason string }

func (e *Error) Error() string { return e.reason }

func fail(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// split returns (host, path) for a target.
func split(raw string) (string, string, error) {
	s := strings.TrimFunc(raw, isSpace)
	if s == "" {
		return "", "", fail("empty target")
	}
	for _, r := range s {
		if isSpace(r) || r > 126 {
			return "", "", fail("whitespace or non-ASCII characters")
		}
	}
	if !strings.Contains(s, "/") {
		return "", "", fail("not a repository (want owner/repo or a project URL)")
	}
	if strings.ContainsAny(s, "?#") {
		return "", "", fail("query or fragment is not part of a repository identity")
	}
	var host, path string
	if scheme, rest, ok := strings.Cut(s, "://"); ok {
		if strings.ToLower(scheme) != "https" {
			return "", "", fail("only https URLs are accepted")
		}
		host, path, _ = strings.Cut(rest, "/")
		if path == "" {
			return "", "", fail("URL has no repository path")
		}
	} else if first, _, _ := strings.Cut(s, "/"); strings.Count(s, "/") == 1 &&
		!strings.Contains(first, ".") && !strings.ContainsAny(s, "@:") {
		return "github.com", s, nil // bare owner/repo keeps its GitHub meaning
	} else {
		host, path, _ = strings.Cut(s, "/")
	}
	if strings.Contains(host, "@") {
		return "", "", fail("userinfo in host is not allowed")
	}
	if strings.Contains(host, ":") {
		return "", "", fail("ports and scp-style addresses are not allowed")
	}
	host = strings.ToLower(host)
	host = strings.TrimPrefix(host, "www.")
	if _, ok := hosts[host]; !ok {
		return "", "", fail("unsupported host %s (supported: github.com, gitlab.com)", pyRepr(host))
	}
	return host, path, nil
}

// Canonicalize resolves one target or explains why it is rejected.
func Canonicalize(raw string) (Target, error) {
	host, path, err := split(raw)
	if err != nil {
		return Target{}, err
	}
	path = strings.TrimRight(path, "/")
	path = strings.TrimSuffix(path, ".git")
	segments := strings.Split(path, "/")
	for _, seg := range segments {
		if seg == "" {
			return Target{}, fail("empty path segment")
		}
	}
	if hosts[host] == "github" {
		if len(segments) != 2 {
			return Target{}, fail("a GitHub target is exactly owner/repo")
		}
		owner, repo := segments[0], segments[1]
		if !githubOwner.MatchString(owner) || strings.HasSuffix(owner, "-") || strings.Contains(owner, "--") {
			return Target{}, fail("invalid GitHub owner %s", pyRepr(owner))
		}
		if !githubRepo.MatchString(repo) || repo == "." || repo == ".." {
			return Target{}, fail("invalid GitHub repository name %s", pyRepr(repo))
		}
		full := owner + "/" + repo
		return Target{
			Provider: "github",
			Host:     host,
			Path:     full,
			Key:      full,
			Slug:     owner + "-" + repo,
			WebURL:   "https://github.com/" + full,
			CloneURL: "https://github.com/" + full + ".git",
			API:      "repos/" + full,
		}, nil
	}
	if len(segments) < 2 {
		return Target{}, fail("a GitLab target is group[/subgroup...]/project")
	}
	for _, seg := range segments {
		if seg == "-" {
			return Target{}, fail("page URL inside a project; pass the project URL itself")
		}
	}
	if len(segments) > gitlabMaxSegments {
		return Target{}, fail("too many GitLab path segments")
	}
	for _, seg := range segments {
		if !gitlabSegment.MatchString(seg) || strings.Contains(seg, "..") ||
			strings.HasSuffix(seg, ".git") || strings.HasSuffix(seg, ".atom") {
			return Target{}, fail("invalid GitLab path segment %s", pyRepr(seg))
		}
	}
	full := strings.Join(segments, "/")
	return Target{
		Provider: "gitlab",
		Host:     host,
		Path:     full,
		Key:      host + "/" + full,
		Slug:     host + "-" + strings.ReplaceAll(full, "/", "-"),
		WebURL:   "https://" + host + "/" + full,
		CloneURL: "https://" + host + "/" + full + ".git",
		// The project id form: the full path with "/" escaped (segments are
		// validated to [A-Za-z0-9_.-], so nothing else needs escaping).
		API: "https://" + host + "/api/v4/projects/" + url.PathEscape(full),
	}, nil
}

// Main is the `aeon tool repo-target` entry point: exit 0 with one JSON
// line per target, or exit 2 with every rejection on stderr and nothing on
// stdout.
func Main(args []string, stdout, stderr io.Writer) int {
	var raws, denyRaws []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--deny" {
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "--deny needs a value")
				return 2
			}
			i++
			denyRaws = append(denyRaws, args[i])
			continue
		}
		raws = append(raws, args[i])
	}
	if len(raws) == 0 {
		fmt.Fprintf(stderr, "usage: aeon tool repo-target %s\n", Usage)
		return 2
	}
	denied := make(map[string]bool, len(denyRaws))
	for _, raw := range denyRaws {
		t, err := Canonicalize(raw)
		if err != nil {
			fmt.Fprintf(stderr, "invalid --deny target %s: %v\n", pyRepr(raw), err)
			return 2
		}
		// GitHub and GitLab resolve owner/repo case-insensitively, so
		// AeonFun/Aeon is the same repository as aeonfun/aeon.
		denied[strings.ToLower(t.Key)] = true
	}
	var out []Target
	var errs []string
	for _, raw := range raws {
		t, err := Canonicalize(raw)
		if err != nil {
			errs = append(errs, fmt.Sprintf("unsupported target %s: %v", pyRepr(raw), err))
			continue
		}
		if denied[strings.ToLower(t.Key)] {
			errs = append(errs, fmt.Sprintf("target %s is on the --deny list", t.Key))
			continue
		}
		out = append(out, t)
	}
	if len(errs) > 0 {
		fmt.Fprintln(stderr, strings.Join(errs, "\n"))
		return 2
	}
	for _, t := range out {
		fmt.Fprintln(stdout, t.Line())
	}
	return 0
}

// isSpace is Python's str.isspace, which also counts the ASCII separators
// U+001C..U+001F.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// pyRepr quotes s the way Python's repr() does, so rejection messages read
// exactly as they did from the Python helper: single quotes unless s holds a
// single quote and no double quote, backslash escapes for the quote, the
// backslash and non-printable characters.
func pyRepr(s string) string {
	quote := '\''
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range s {
		switch {
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteRune(quote)
	return b.String()
}
