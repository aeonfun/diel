package due

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

const maxIssueBodyBytes = 64 * 1024

// Match is true when a skill's `on` list includes this GitHub event.
// "issues" matches issues.opened. "issues.opened" matches only that action.
func Match(on []string, event, action string) bool {
	event = strings.ToLower(strings.TrimSpace(event))
	action = strings.ToLower(strings.TrimSpace(action))
	if event == "" || len(on) == 0 {
		return false
	}
	key := event
	if action != "" {
		key = event + "." + action
	}
	for _, o := range on {
		o = strings.ToLower(strings.TrimSpace(o))
		if o == "" {
			continue
		}
		if o == "*" || o == event || o == key {
			return true
		}
	}
	return false
}

func EventSkills(skills []*skill.Skill, event, action string) []string {
	var out []string
	for _, s := range skills {
		if s == nil || !s.Enabled {
			continue
		}
		if Match(s.On, event, action) {
			out = append(out, s.Name)
		}
	}
	return out
}

// githubEvent is the subset of a GitHub webhook / repository_dispatch payload
// that GitHubEvent reports on. Unknown keys are dropped by encoding/json and
// a missing issue/pull_request leaves its ref zero-valued (empty fields).
type githubEvent struct {
	Action      string `json:"action"`
	Issue       ghRef  `json:"issue"`
	PullRequest ghRef  `json:"pull_request"`
	// Comment is set on comment events (issue_comment,
	// pull_request_review_comment, discussion_comment, commit_comment). Its id
	// tells two comments on one issue or PR apart in the dedupe key.
	Comment struct {
		ID                int64  `json:"id"`
		AuthorAssociation string `json:"author_association"`
		User              struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"comment"`
	Repository struct {
		FullName string `json:"full_name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
}

type ghRef struct {
	ID      int64      `json:"id"`
	NodeID  string     `json:"node_id"`
	Number  flexNumber `json:"number"`
	HTMLURL string     `json:"html_url"`
	Title   string     `json:"title"`
	Body    string     `json:"body"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	AuthorAssociation string `json:"author_association"`
	Labels            []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// flexNumber is a number rendered as its string form. It tolerates both a JSON
// number (repository dispatch / webhook issue+PR numbers) and a quoted string
// (some repository_dispatch client_payloads carry the number as a string).
// Any unexpected token is swallowed to an empty value rather than failing the
// whole payload, matching the pre-typed parser's default-case behavior.
type flexNumber string

func (n *flexNumber) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) == nil {
			*n = flexNumber(s)
		}
		return nil
	}
	var f float64
	if json.Unmarshal(b, &f) == nil {
		*n = flexNumber(fmt.Sprintf("%.0f", f))
	}
	return nil
}

func GitHubEvent(path string) (action, summary string) {
	f, _ := githubEventFields(path)
	return f.action, f.summary
}

// trustedAssociations are the author_association values of someone with a
// standing in the repository.
var trustedAssociations = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true}

// GitHubEventSender reports whether the event at path was sent by someone
// trusted with the repository, and names the sender. An event that carries an
// issue, a pull request or a comment is trusted when the sender is the
// repository's owner, or wrote that item and is an owner, member or
// collaborator (GitHub gives no association for the sender itself, so an
// edit by someone other than the author counts only from the owner). An event
// without one (push, schedule, a dispatch, which need write access) is
// trusted. A payload that cannot be read is not.
func GitHubEventSender(path string) (trusted bool, sender string) {
	p, err := readGitHubEvent(path)
	if err != nil {
		return false, ""
	}
	sender = p.Sender.Login
	var author, assoc string
	switch {
	case p.Comment.ID != 0 || p.Comment.User.Login != "":
		author, assoc = p.Comment.User.Login, p.Comment.AuthorAssociation
	case p.PullRequest.Number != "" || p.PullRequest.User.Login != "":
		author, assoc = p.PullRequest.User.Login, p.PullRequest.AuthorAssociation
	case p.Issue.Number != "" || p.Issue.User.Login != "":
		author, assoc = p.Issue.User.Login, p.Issue.AuthorAssociation
	default:
		return true, sender
	}
	if sender != "" && strings.EqualFold(sender, p.Repository.Owner.Login) {
		return true, sender
	}
	return sender != "" && strings.EqualFold(sender, author) && trustedAssociations[strings.ToUpper(assoc)], sender
}

// CheckGitHubEvent reports why the event payload at path cannot be read or
// parsed as JSON, or nil when it can. run-event refuses an event whose payload
// it cannot read: with no action it would match only a bare `on` entry, or
// match nothing and exit 0 with no record.
func CheckGitHubEvent(path string) error {
	_, err := readGitHubEvent(path)
	return err
}

// GitHubEventInput returns the bounded source object handed to an
// event-triggered run. The repository argument comes from GITHUB_REPOSITORY and
// wins over the payload copy, which keeps the source bound to the Actions
// context rather than to attacker-controlled JSON passed to run-event locally.
func GitHubEventInput(path, repository, event string) *ledger.RunEvent {
	payload, err := readGitHubEvent(path)
	if err != nil {
		return nil
	}
	repository = strings.TrimSpace(repository)
	if repository == "" {
		repository = bounded(strings.TrimSpace(payload.Repository.FullName), 256)
	}
	in := &ledger.RunEvent{
		Version:    1,
		Provider:   "github",
		Event:      strings.ToLower(strings.TrimSpace(event)),
		Action:     strings.ToLower(strings.TrimSpace(payload.Action)),
		Repository: repository,
		Sender:     bounded(payload.Sender.Login, 256),
	}
	if payload.Issue.Number != "" {
		body, truncated := boundedWithFlag(payload.Issue.Body, maxIssueBodyBytes)
		labels := make([]string, 0, len(payload.Issue.Labels))
		for _, label := range payload.Issue.Labels {
			if name := bounded(strings.TrimSpace(label.Name), 256); name != "" {
				labels = append(labels, name)
				if len(labels) == 100 {
					break
				}
			}
		}
		in.Issue = &ledger.IssueInput{
			ID:            payload.Issue.ID,
			NodeID:        bounded(payload.Issue.NodeID, 256),
			Number:        bounded(string(payload.Issue.Number), 32),
			URL:           bounded(payload.Issue.HTMLURL, 2048),
			Title:         bounded(payload.Issue.Title, 1024),
			Body:          body,
			BodyTruncated: truncated,
			Author:        bounded(payload.Issue.User.Login, 256),
			Labels:        labels,
		}
	}
	return in
}

func bounded(s string, n int) string {
	v, _ := boundedWithFlag(s, n)
	return v
}

func boundedWithFlag(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	return strings.ToValidUTF8(s[:n], ""), true
}

func readGitHubEvent(path string) (githubEvent, error) {
	var payload githubEvent
	raw, err := os.ReadFile(path)
	if err != nil {
		return payload, err
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return payload, err
	}
	return payload, nil
}

// eventFields is what githubEventFields reads out of a payload.
type eventFields struct {
	action, number, title, summary string
	// commentID is the comment's id on a comment event, "" otherwise.
	commentID string
}

// githubEventFields parses the payload once and returns the action, the affected
// issue/PR number and title, the comment id of a comment event, and the
// rendered summary. GitHubEvent and the semantic-dedupe key both read from it
// so they never diverge. err is set when the payload could not be read or
// parsed; the summary then says which.
func githubEventFields(path string) (eventFields, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return eventFields{summary: "github_event (payload unreadable)"}, err
	}
	var payload githubEvent
	if err := json.Unmarshal(raw, &payload); err != nil {
		return eventFields{summary: "github_event (payload not json)"}, err
	}
	f := eventFields{action: payload.Action, number: string(payload.Issue.Number)}
	if f.number == "" {
		f.number = string(payload.PullRequest.Number)
	}
	f.title = payload.Issue.Title
	if f.title == "" {
		f.title = payload.PullRequest.Title
	}
	if len(f.title) > 80 {
		f.title = f.title[:80]
	}
	if payload.Comment.ID != 0 {
		f.commentID = strconv.FormatInt(payload.Comment.ID, 10)
	}
	f.summary = fmt.Sprintf("github_event action=%s number=%s title=%s", f.action, f.number, f.title)
	return f, nil
}

// GitHubEventDedupe builds the semantic dedupe key and a human label for a GitHub
// event, so a repeated event for the same subject (an issue edited five times, a
// PR synchronized on every push) is recognized as the same work. The key spans
// {project=repo, subject=#number, problem=event.action, outcome=title}; the
// number anchors it to one issue/PR while the title tolerates minor edits through
// normalization. A comment event also carries the comment id, so a second
// comment on the same issue or PR is new work while a redelivery of the same
// comment still dedupes (#581); every other event keeps its four-part key, so
// sightings already in the ledger still match. Returns "" when there is no
// identifying content, or when the payload cannot be read: a key built from
// the event name alone would collapse every event of that type onto one key
// for the whole window.
func GitHubEventDedupe(path, repo, event string) (key, label string) {
	f, err := githubEventFields(path)
	if err != nil {
		return "", ""
	}
	problem := event
	if f.action != "" {
		problem = event + "." + f.action
	}
	if f.commentID != "" {
		key = SemanticKey(repo, "#"+f.number, problem, f.title, "comment "+f.commentID)
		label = fmt.Sprintf("%s %s #%s comment %s %s", repo, problem, f.number, f.commentID, f.title)
		return key, strings.TrimSpace(label)
	}
	key = SemanticKey(repo, "#"+f.number, problem, f.title)
	label = fmt.Sprintf("%s %s #%s %s", repo, problem, f.number, f.title)
	return key, strings.TrimSpace(label)
}
