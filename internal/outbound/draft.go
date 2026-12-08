// Package outbound is the engine side of [security] outbound = "approve": it
// turns each disclosure draft a skill staged in memory/pending-disclosures into
// one approval card, and sends a draft only after the operator approved that
// exact version, with a credential no skill run ever holds. Skill runs stay
// stage-only exactly as with "off"; everything here is deterministic Go.
package outbound

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aeonfun/aeon-next/internal/repotarget"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// DraftDir is where skills stage disclosure drafts (top level only; resolved/
// holds settled ones).
const DraftDir = "memory/pending-disclosures"

// Channels the dispatcher can send on. Anything else (a portal form, a public
// PR or issue, a merge request) is manual: listed, never carded or sent. A
// draft with no channel: field is unrouted: listed, flagged by doctor and
// noticed once on the channels, never guessed at or sent.
const (
	ChannelPVR      = "pvr"
	ChannelEmail    = "email"
	ChannelManual   = "manual"
	ChannelUnrouted = "unrouted"
)

// Body markers. An email body sits between the EMAIL-BODY pair (the security
// pack's format); a PVR uses the REPORT-BODY pair, else the email body.
// Text outside the markers is operator-only and never sent.
const (
	emailStart  = "<!-- EMAIL-BODY-START -->"
	emailEnd    = "<!-- EMAIL-BODY-END -->"
	reportStart = "<!-- REPORT-BODY-START -->"
	reportEnd   = "<!-- REPORT-BODY-END -->"
)

// Draft is one staged disclosure as read from disk.
type Draft struct {
	ID   string // file stem; also the record name under memory/outbound
	Path string // workspace-relative, slash-separated
	Hash string // sha256 of the file bytes: the version a decision applies to

	Repo       string // canonical owner/repo (API path)
	RepoKey    string // lowercase key grants are matched against
	Severity   string
	Confidence string
	Channel    string
	Status     string
	Title      string
	To         string // email recipient
	Body       string
	CWE        string
	CWEs       []string // the CWE ids in CWE, for a PVR
	Ecosystem  string   // PVR package ecosystem
	Package    string   // PVR package name
	CVSS       string   // PVR CVSS 3.x base vector, sent in place of Severity
	Note       string   // a flag for the card: possibly known, links
	Problem    string   // why it cannot be sent, "" when sendable

	fm map[string]string
}

// sendableStatuses are the draft states that still await a send. Anything else
// (hold, recheck-needed, needs-validation, sent, declined, ...) is left alone.
var sendableStatuses = map[string]bool{
	"": true, "pending": true, "pending-operator-send": true, "auto-send-ready": true,
}

// idRe bounds a draft id to a safe file name.
var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,150}$`)

var emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)

// Awaiting reports whether the draft is in a state that still awaits a send.
func (d *Draft) Awaiting() bool {
	return sendableStatuses[d.Status] && !truthy(d.fm["human_only"]) && !truthy(d.fm["ai_report_ban"])
}

// Sendable reports whether the dispatcher can card and send it.
func (d *Draft) Sendable() bool {
	return d.Awaiting() && (d.Channel == ChannelPVR || d.Channel == ChannelEmail) && d.Problem == ""
}

// Unrouted reports whether the draft awaits a send but names no channel, so
// the operator has to be told rather than the draft silently skipped.
func (d *Draft) Unrouted() bool {
	return d.Awaiting() && d.Channel == ChannelUnrouted
}

// Blocked reports whether the draft awaits a send on pvr or email but cannot
// be sent as written (Problem), which the operator is told about too.
func (d *Draft) Blocked() bool {
	return d.Awaiting() && (d.Channel == ChannelPVR || d.Channel == ChannelEmail) && d.Problem != ""
}

// ListDrafts reads every top-level draft in DraftDir, sorted by id. A file
// that cannot be read is skipped; an unsafe name is never read.
func ListDrafts(workspace string) ([]*Draft, error) {
	entries, err := os.ReadDir(filepath.Join(workspace, filepath.FromSlash(DraftDir)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Draft
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".md") {
			continue
		}
		d, err := ReadDraft(workspace, strings.TrimSuffix(name, ".md"))
		if err != nil {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out, nil
}

// ReadDraft reads the draft with id from DraftDir.
func ReadDraft(workspace, id string) (*Draft, error) {
	if !idRe.MatchString(id) {
		return nil, errors.New("not a draft id: " + strconv.Quote(id))
	}
	rel := DraftDir + "/" + id + ".md"
	// A run could have left a link here; only a regular file is a draft.
	raw, _, err := scope.ReadFileNoFollow(workspace, rel)
	if err != nil {
		return nil, err
	}
	return parseDraft(id, rel, raw), nil
}

func parseDraft(id, rel string, raw []byte) *Draft {
	sum := sha256.Sum256(raw)
	text := strings.ReplaceAll(strings.TrimPrefix(string(raw), "\ufeff"), "\r\n", "\n")
	fm, dup := frontmatter(text)
	d := &Draft{
		ID: id, Path: rel, Hash: hex.EncodeToString(sum[:]), fm: fm,
		Severity:   strings.ToLower(fm["severity"]),
		Confidence: strings.ToLower(fm["confidence"]),
		Status:     strings.ReplaceAll(strings.ToLower(fm["status"]), "_", "-"),
		CWE:        fm["cwe"],
		Ecosystem:  strings.ToLower(fm["package_ecosystem"]),
		Package:    fm["package_name"],
	}
	if t, err := repotarget.Canonicalize(fm["repo"]); err == nil {
		d.Repo, d.RepoKey = t.Path, strings.ToLower(t.Key)
		if t.Provider != "github" {
			d.Problem = "not a GitHub repo"
		}
	} else {
		d.Problem = "no valid repo: field"
	}
	switch strings.ToLower(fm["channel"]) {
	case "pvr", "ghsa", "github-pvr":
		d.Channel = ChannelPVR
	case "email":
		d.Channel = ChannelEmail
	case "":
		d.Channel = ChannelUnrouted
	default:
		d.Channel = ChannelManual
	}
	switch d.Channel {
	case ChannelEmail:
		d.Title = fm["email_subject"]
		d.To = fm["contact_email"]
		d.Body = between(text, emailStart, emailEnd)
		if !emailRe.MatchString(d.To) {
			d.setProblem("contact_email is not a plain email address")
		}
	case ChannelPVR:
		d.Title = fm["title"]
		if d.Title == "" {
			d.Title = fm["email_subject"]
		}
		d.Body = between(text, reportStart, reportEnd)
		if d.Body == "" {
			// The email body is plain text: fenced, so GitHub's Markdown does
			// not turn a diff's "+" lines into bullets.
			if b := between(text, emailStart, emailEnd); b != "" {
				d.Body = fence(b)
			}
		}
	}
	if d.Channel == ChannelPVR || d.Channel == ChannelEmail {
		if d.Title == "" {
			d.setProblem("no title or email_subject")
		}
		if d.Body == "" {
			d.setProblem("no body between the body markers")
		}
	}
	switch {
	case dup != "":
		// A reader taking the first and one taking the last would disagree
		// (status: twice keeps a sent draft sendable), so neither is sent.
		d.Problem = "the frontmatter sets " + dup + " more than once"
	default:
		for _, f := range [][2]string{{"title", fm["title"]}, {"email_subject", fm["email_subject"]}, {"contact_email", d.To}, {"repo", fm["repo"]}} {
			if bad := badChar(f[1]); bad != "" {
				d.Problem = f[0] + " holds " + bad
				break
			}
		}
	}
	if d.Channel == ChannelPVR {
		d.pvrFields(text)
	}
	if fm["disclosure_class"] == "possibly-known" {
		d.Note = "possibly known upstream; check the draft's known_links before sending"
	}
	return d
}

// MaxSummary is the longest PVR summary (the draft's title) GitHub takes.
const MaxSummary = 1024

// pvrEcosystems maps what a draft may write as package_ecosystem to the
// ecosystem GitHub's advisory API accepts. An empty one is "other".
var pvrEcosystems = map[string]string{
	"": "other", "other": "other",
	"pip": "pip", "pypi": "pip", "python": "pip",
	"npm": "npm", "node": "npm", "nodejs": "npm", "javascript": "npm", "js": "npm", "typescript": "npm", "yarn": "npm", "pnpm": "npm",
	"maven": "maven", "java": "maven", "gradle": "maven", "kotlin": "maven",
	"nuget": "nuget", ".net": "nuget", "dotnet": "nuget", "csharp": "nuget", "c#": "nuget",
	"composer": "composer", "packagist": "composer", "php": "composer",
	"go": "go", "golang": "go", "gomod": "go", "go modules": "go",
	"rust": "rust", "cargo": "rust", "crates.io": "rust", "crates": "rust", "crate": "rust",
	"erlang": "erlang", "hex": "erlang", "elixir": "erlang",
	"actions": "actions", "github-actions": "actions", "github actions": "actions",
	"pub": "pub", "dart": "pub", "flutter": "pub",
	"rubygems": "rubygems", "gem": "rubygems", "gems": "rubygems", "ruby": "rubygems",
	"swift": "swift", "swiftpm": "swift", "swift package manager": "swift",
}

var cweRe = regexp.MustCompile(`(?i)\bCWE-(\d+)\b`)

var cvssRe = regexp.MustCompile(`^CVSS:3\.[01]/AV:[NALP]/AC:[LH]/PR:[NLH]/UI:[NR]/S:[UC]/C:[NLH]/I:[NLH]/A:[NLH]$`)

// pvrFields settles what GitHub's report API takes: a known ecosystem, CWE
// ids one by one, its severity words or a CVSS 3.x base vector and a summary
// within MaxSummary. What
// it cannot take is a Problem now, not a 422 at send time.
func (d *Draft) pvrFields(text string) {
	eco, ok := pvrEcosystems[strings.TrimSpace(d.Ecosystem)]
	if !ok {
		d.setProblem("package_ecosystem " + strconv.Quote(d.Ecosystem) + " is not one GitHub accepts (pip, npm, maven, nuget, composer, go, rust, erlang, actions, pub, rubygems, swift, other)")
	}
	d.Ecosystem = eco
	d.CWEs = nil
	for _, m := range cweRe.FindAllStringSubmatch(d.CWE, -1) {
		if id := "CWE-" + strings.TrimLeft(m[1], "0"); !slices.Contains(d.CWEs, id) && id != "CWE-" {
			d.CWEs = append(d.CWEs, id)
		}
	}
	if d.Severity == "moderate" {
		d.Severity = "medium"
	}
	d.CVSS = ""
	if v := strings.TrimSpace(d.fm["cvss_vector"]); v != "" {
		if cvssRe.MatchString(v) {
			d.CVSS = v
		} else {
			d.setProblem("cvss_vector " + strconv.Quote(v) + " is not a CVSS 3.x base vector")
		}
	}
	if n := utf8.RuneCountInString(d.Title); n > MaxSummary {
		d.setProblem(fmt.Sprintf("the title is %d characters; a PVR summary takes at most %d", n, MaxSummary))
	}
}

// fence wraps text in a code fence longer than any backtick run inside it.
func fence(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	f := strings.Repeat("`", max(3, longest+1))
	return f + "text\n" + text + "\n" + f
}

func (d *Draft) setProblem(p string) {
	if d.Problem == "" {
		d.Problem = p
	}
}

// between returns the trimmed text between the first start marker and the end
// marker after it, or "".
func between(text, start, end string) string {
	_, rest, ok := strings.Cut(text, start)
	if !ok {
		return ""
	}
	body, _, ok := strings.Cut(rest, end)
	if !ok {
		return ""
	}
	return strings.TrimSpace(body)
}

func truthy(v string) bool {
	switch strings.ToLower(v) {
	case "true", "yes", "1":
		return true
	}
	return false
}

// badChar names a control character or a bidi override or isolate in v,
// "" when it has none: either could make a card line or an email subject
// read as something it is not.
func badChar(v string) string {
	for _, r := range v {
		switch {
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			return fmt.Sprintf("a control character (U+%04X)", r)
		case (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f || r == 0x061c:
			return fmt.Sprintf("a bidi control (U+%04X)", r)
		}
	}
	return ""
}

// frontmatter reads the top-level scalar keys of a leading --- block, and
// names the first key set twice ("" when none is). Indented lines (list
// items, nested maps) are skipped.
func frontmatter(text string) (map[string]string, string) {
	out := map[string]string{}
	dup := ""
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return out, ""
	}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '-' || line[0] == '#' {
			continue
		}
		key, raw, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		k := strings.TrimSpace(key)
		if _, seen := out[k]; seen && dup == "" {
			dup = k
		}
		out[k] = scalar(raw)
	}
	return out, dup
}

func scalar(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '"' {
		if v, err := strconv.Unquote(s); err == nil {
			return v
		}
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if before, _, ok := strings.Cut(s, " #"); ok {
		s = before
	}
	return strings.TrimSpace(s)
}

// setFrontmatter rewrites the draft at rel with each key set to its value:
// an existing top-level line is replaced, a new key goes before the closing
// ---. The body is never touched.
func setFrontmatter(workspace, rel string, kv [][2]string) error {
	raw, _, err := scope.ReadFileNoFollow(workspace, rel)
	if err != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) == 0 || strings.TrimSpace(strings.TrimPrefix(lines[0], "\ufeff")) != "---" {
		return errors.New(rel + " has no frontmatter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return errors.New(rel + " has an unterminated frontmatter")
	}
	for _, p := range kv {
		line := p[0] + ": " + yamlValue(p[1])
		found := false
		for i := 1; i < end; i++ {
			if strings.HasPrefix(lines[i], p[0]+":") {
				lines[i], found = line, true
				break
			}
		}
		if !found {
			lines = append(lines[:end], append([]string{line}, lines[end:]...)...)
			end++
		}
	}
	_, err = scope.WriteFileNoFollow(workspace, rel, []byte(strings.Join(lines, "\n")))
	return err
}

// yamlValue quotes a value that would not read back as the same plain scalar.
func yamlValue(v string) string {
	if v == "" || strings.ContainsAny(v, ":#'\"\n") || strings.TrimSpace(v) != v {
		return strconv.Quote(v)
	}
	return v
}
